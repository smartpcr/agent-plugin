// Package jobs is the Background jobs view model (DH-D-UIWORK-7): the jobs a
// session can see, live rows first in start order, then a folded "Finished"
// group with the most recent settlement first. A running job offers Stop,
// which posts area A19's job.cancel; the section is absent while no job is
// visible.
package jobs

import (
	"slices"
	"time"

	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Row is one job.
type Row struct {
	ID      jobreg.ID
	Kind    string
	Label   string
	Owner   session.ID
	Status  jobreg.Status
	Started time.Time
	// Progress is the producer's last progress line, while live.
	Progress string
	// Settled is when the job ended; zero while live.
	Settled  time.Time
	Cause    jobreg.Cause
	Reason   string
	ExitCode *int
	// Unknown is set when the host ended under the job: its outcome is not
	// known, and it never shows as running.
	Unknown bool
	// CanStop is whether the row carries the Stop control.
	CanStop bool
}

// List is the Background jobs section.
type List struct {
	Live     []Row
	Finished []Row
}

// Absent is whether the section is left out: no job is visible.
func (l List) Absent() bool { return len(l.Live) == 0 && len(l.Finished) == 0 }

// Build is the section over the visible job views vs.
func Build(vs []jobreg.View) List {
	var l List
	for _, v := range vs {
		r := Row{ID: v.ID, Kind: v.Kind, Label: v.Label, Owner: v.Owner.Session, Status: v.Status,
			Started: v.Started, Progress: v.Progress}
		if v.Settled != nil {
			r.Status, r.Settled, r.Cause, r.Reason, r.ExitCode = v.Settled.Status, v.Settled.At, v.Settled.Cause,
				v.Settled.Reason, v.Settled.ExitCode
			r.Progress = ""
			r.Unknown = v.Settled.Cause == jobreg.CauseHostExit
		}
		if r.Status.Terminal() {
			l.Finished = append(l.Finished, r)
			continue
		}
		r.CanStop = r.Status == jobreg.StatusRunning
		l.Live = append(l.Live, r)
	}
	slices.SortStableFunc(l.Live, func(a, b Row) int { return a.Started.Compare(b.Started) })
	slices.SortStableFunc(l.Finished, func(a, b Row) int { return b.Settled.Compare(a.Settled) })
	return l
}
