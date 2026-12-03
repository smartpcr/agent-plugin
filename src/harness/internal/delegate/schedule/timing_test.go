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
