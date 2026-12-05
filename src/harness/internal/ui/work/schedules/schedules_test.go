package schedules_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/schedules"
)

// TestSchedulesFromTheService: each status offers its controls (active: pause,
// run, edit; paused: resume, run, edit; ended and invalid: delete only, so an
// invalid row has no form), a pending reused conversation is the target link,
// and the status, title and target filters narrow the list
// (DH-T-UIWORK-20, TC-33 gate half).
func TestSchedulesFromTheService(t *testing.T) {
	next := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	daily := schedule.Timing{Kind: schedule.KindDaily, Clock: "09:00", Zone: "America/New_York"}
	ss := []schedule.Schedule{
		{ID: "a", Revision: 3, Title: "Morning report", Timing: daily, NextAt: next, Status: schedule.StatusActive,
			Target: schedule.Target{Kind: schedule.TargetSession, Session: "s1"}, Author: schedule.AuthorHuman},
		{ID: "b", Revision: 1, Title: "Weekly digest", Timing: daily, Status: schedule.StatusPaused, StatusReason: "paused by the owner",
			Target: schedule.Target{Kind: schedule.TargetNewOnce}, PendingSession: "s9", Author: schedule.AuthorModel},
		{ID: "c", Revision: 7, Title: "One shot", Timing: schedule.Timing{Kind: schedule.KindAt}, Status: schedule.StatusEnded,
			Target: schedule.Target{Kind: schedule.TargetNew}, Author: schedule.AuthorHuman},
		{ID: "d", Revision: 2, Title: "Broken", Timing: schedule.Timing{Kind: schedule.KindCron, Zone: "Mars/Base"}, Status: schedule.StatusInvalid,
			Err: "unknown time zone", Target: schedule.Target{Kind: schedule.TargetNew}, Author: schedule.AuthorModel},
	}
	got := schedules.Build(ss, schedules.Filter{})
	want := schedules.List{Ended: 1, Rows: []schedules.Row{
		{ID: "a", Revision: 3, Title: "Morning report", Kind: schedule.KindDaily, Zone: "America/New_York", Status: schedule.StatusActive,
			NextAt: next, Target: schedule.TargetSession, TargetLink: "/sessions/s1", Author: schedule.AuthorHuman,
			CanEdit: true, CanPause: true, CanRun: true, CanDelete: true},
		{ID: "b", Revision: 1, Title: "Weekly digest", Kind: schedule.KindDaily, Zone: "America/New_York", Status: schedule.StatusPaused,
			Reason: "paused by the owner", Target: schedule.TargetNewOnce, TargetLink: "/sessions/s9", Author: schedule.AuthorModel,
			CanEdit: true, CanResume: true, CanRun: true, CanDelete: true},
		{ID: "c", Revision: 7, Title: "One shot", Kind: schedule.KindAt, Status: schedule.StatusEnded, Target: schedule.TargetNew,
			Author: schedule.AuthorHuman, CanDelete: true},
		{ID: "d", Revision: 2, Title: "Broken", Kind: schedule.KindCron, Zone: "Mars/Base", Status: schedule.StatusInvalid,
			Err: "unknown time zone", Target: schedule.TargetNew, Author: schedule.AuthorModel, CanDelete: true},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("schedules\n got %+v\nwant %+v", got, want)
	}
	ids := func(l schedules.List) (out []schedule.ID) {
		for _, r := range l.Rows {
			out = append(out, r.ID)
		}
		return out
	}
	for _, c := range []struct {
		f    schedules.Filter
		want []schedule.ID
	}{
		{schedules.Filter{Status: schedule.StatusPaused}, []schedule.ID{"b"}},
		{schedules.Filter{Q: "  REPORT "}, []schedule.ID{"a"}},
		{schedules.Filter{Target: "s9"}, []schedule.ID{"b"}},
		{schedules.Filter{Q: "nothing"}, nil},
	} {
		if got := ids(schedules.Build(ss, c.f)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("filter %+v: %v, want %v", c.f, got, c.want)
		}
	}
}
