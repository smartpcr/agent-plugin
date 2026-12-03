//go:build scenario

package scenarios

import (
	"testing"
)

// The DH-E-SUBAGENT-6 board oracle accepts a release with a cause followed by a
// claim by another member and the blocked task claimed after the first
// completes, and refuses a second owner, an early claim of the blocked task and
// a release that is never claimed again.
func TestBoardFaults(t *testing.T) {
	good := []teamTask{
		{ID: "1", Revision: 1, Status: "pending"},
		{ID: "2", Revision: 1, Status: "pending"},
		{ID: "1", Revision: 2, Status: "in_progress", Owner: "m1"},
		{ID: "1", Revision: 3, Status: "pending", Cause: "owner-aborted"},
		{ID: "1", Revision: 4, Status: "in_progress", Owner: "m3"},
		{ID: "1", Revision: 5, Status: "completed", Owner: "m3"},
		{ID: "2", Revision: 2, Status: "in_progress", Owner: "m2"},
	}
	if bad := boardFaults(good, "1", "2"); len(bad) > 0 {
		t.Errorf("a good board was refused: %v", bad)
	}
	for name, tasks := range map[string][]teamTask{
		"two owners":   {good[0], good[1], good[2], {ID: "1", Revision: 3, Status: "in_progress", Owner: "m2"}, good[5]},
		"early claim":  {good[0], good[1], good[2], good[6], good[3], good[4], good[5]},
		"no reclaim":   {good[0], good[1], good[2], good[3], {ID: "1", Revision: 4, Status: "completed"}},
		"no release":   {good[0], good[1], good[2], {ID: "1", Revision: 3, Status: "completed", Owner: "m1"}, good[6]},
		"no completed": good[:5],
	} {
		if bad := boardFaults(tasks, "1", "2"); len(bad) == 0 {
			t.Errorf("%s: the board oracle accepted %+v", name, tasks)
		}
	}
}

// DH-E-JOBS-3's rows must each deliver a distinct occurrence and reach ran.
func TestDeliveryFaults(t *testing.T) {
	if bad := deliveryFaults([]string{"s1 t1 sch:1 ran", "s1 t2 sch:2 ran"}); len(bad) > 0 {
		t.Errorf("good rows refused: %v", bad)
	}
	for _, rows := range [][]string{
		{"s1 t1 sch:1 ran", "s1 t1 sch:2 ran"},
		{"s1 t1 sch:1 enqueued"},
		{"s1 t1 ran"},
	} {
		if bad := deliveryFaults(rows); len(bad) == 0 {
			t.Errorf("rows %q accepted", rows)
		}
	}
}

// The reminder fields DH-E-JOBS-3 reads come from their own lines.
func TestReminderField(t *testing.T) {
	text := "[SCHEDULE REMINDER] notes\nschedule_id: s1\noccurrence_at: 2026-01-01T00:05:00Z\nlate_by: 4m0s\nmissed: 4\n"
	if got := reminderField(text, "missed"); got != "4" {
		t.Errorf("missed = %q", got)
	}
	if got := reminderField(text, "late_by"); got != "4m0s" {
		t.Errorf("late_by = %q", got)
	}
	if got := reminderField(text, "absent"); got != "" {
		t.Errorf("absent = %q", got)
	}
}

// Rounds count as numbered only from 1 without a gap.
func TestNumbered(t *testing.T) {
	for rounds, want := range map[string]bool{"1,2,3": true, "": false, "2,3": false, "1,3": false} {
		var rs []int
		for _, c := range rounds {
			if c != ',' {
				rs = append(rs, int(c-'0'))
			}
		}
		if got := numbered(rs); got != want {
			t.Errorf("numbered(%v) = %v, want %v", rs, got, want)
		}
	}
}
