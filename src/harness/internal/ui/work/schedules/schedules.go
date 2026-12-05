// Package schedules is the schedule list view model (DH-D-UIWORK-9,
// DH-ADR-UIWORK-6): one row per schedule with when it next fires, why it
// waits, and the controls its status allows: pause, resume, run now, edit and
// delete. An invalid row is listed with its error and has no form.
package schedules

import (
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

// Row is one schedule.
type Row struct {
	ID       schedule.ID
	Revision int64
	Title    string
	Kind     schedule.Kind
	Zone     string
	Status   schedule.Status
	// Reason says why the schedule is paused, ended, invalid or waiting.
	Reason string
	Err    string
	// NextAt is when it next fires; zero when paused or ended.
	NextAt  time.Time
	RetryAt time.Time
	Target  schedule.TargetKind
	// TargetLink is the conversation a delivery goes to, when there is one.
	TargetLink string
	Author     schedule.Author
	// The controls the status allows.
	CanEdit, CanPause, CanResume, CanRun, CanDelete bool
}

// Filter narrows the list: Status is one status or ""; Q is a literal,
// case-insensitive match on the title; Target is a target session or "".
type Filter struct {
	Status schedule.Status
	Q      string
	Target session.ID
	// From is the store offset the page starts at.
	From int
}

// List is the schedules page.
type List struct {
	Rows   []Row
	Filter Filter
	// Ended counts ended rows, the "clear ended" control's subject.
	Ended int
}

// Build is the page over ss (schedule.Service.List, in its order) narrowed by f.
func Build(ss []schedule.Schedule, f Filter) List {
	l := List{Filter: f}
	q := strings.ToLower(strings.TrimSpace(f.Q))
	for _, s := range ss {
		target := s.Target.Session
		if target == "" {
			target = s.PendingSession
		}
		switch {
		case f.Status != "" && s.Status != f.Status,
			q != "" && !strings.Contains(strings.ToLower(s.Title), q),
			f.Target != "" && session.ID(target) != f.Target:
			continue
		}
		r := Row{ID: s.ID, Revision: s.Revision, Title: s.Title, Kind: s.Timing.Kind, Zone: s.Timing.Zone,
			Status: s.Status, Reason: s.StatusReason, Err: s.Err, NextAt: s.NextAt, RetryAt: s.RetryAt,
			Target: s.Target.Kind, TargetLink: work.SessionLink(session.ID(target)), Author: s.Author, CanDelete: true}
		switch s.Status {
		case schedule.StatusActive:
			r.CanEdit, r.CanPause, r.CanRun = true, true, true
		case schedule.StatusPaused:
			r.CanEdit, r.CanResume, r.CanRun = true, true, true
		case schedule.StatusEnded:
			l.Ended++
		}
		l.Rows = append(l.Rows, r)
	}
	return l
}
