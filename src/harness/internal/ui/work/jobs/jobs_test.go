package jobs_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/jobs"
)

// TestJobsFromTheRegistry: live rows first in start order with Stop only on a
// running job, then the finished ones newest settlement first; a job the host
// ended under reads outcome unknown, never running (DH-T-UIWORK-14, TC-33
// gate half).
func TestJobsFromTheRegistry(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	owner := agent.Ref{Session: "s1"}
	zero := 0
	vs := []jobreg.View{
		{ID: "j3", Kind: "shell", Label: "npm test", Owner: owner, Status: jobreg.StatusRunning, Started: at(3), Progress: "42%"},
		{ID: "j1", Kind: "shell", Label: "build", Owner: owner, Status: jobreg.StatusCompleted, Started: at(1),
			Settled: &jobreg.Settlement{Status: jobreg.StatusCompleted, ExitCode: &zero, At: at(2)}},
		{ID: "j2", Kind: "shell", Label: "serve", Owner: owner, Status: jobreg.StatusStopping, Started: at(2)},
		{ID: "j0", Kind: "shell", Label: "watch", Owner: owner, Status: jobreg.StatusRunning, Started: at(0),
			Settled: &jobreg.Settlement{Status: jobreg.StatusFailed, Cause: jobreg.CauseHostExit, Reason: "host exited", At: at(5)}},
		{ID: "j4", Kind: "shell", Label: "sleep", Owner: owner, Status: jobreg.StatusKilled, Started: at(4),
			Settled: &jobreg.Settlement{Status: jobreg.StatusKilled, Cause: jobreg.CauseKilled, At: at(6)}},
	}
	got := jobs.Build(vs)
	want := jobs.List{
		Live: []jobs.Row{
			{ID: "j2", Kind: "shell", Label: "serve", Owner: "s1", Status: jobreg.StatusStopping, Started: at(2)},
			{ID: "j3", Kind: "shell", Label: "npm test", Owner: "s1", Status: jobreg.StatusRunning, Started: at(3), Progress: "42%", CanStop: true},
		},
		Finished: []jobs.Row{
			{ID: "j4", Kind: "shell", Label: "sleep", Owner: "s1", Status: jobreg.StatusKilled, Started: at(4), Settled: at(6), Cause: jobreg.CauseKilled},
			{ID: "j0", Kind: "shell", Label: "watch", Owner: "s1", Status: jobreg.StatusFailed, Started: at(0), Settled: at(5),
				Cause: jobreg.CauseHostExit, Reason: "host exited", Unknown: true},
			{ID: "j1", Kind: "shell", Label: "build", Owner: "s1", Status: jobreg.StatusCompleted, Started: at(1), Settled: at(2), ExitCode: &zero},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("jobs\n got %+v\nwant %+v", got, want)
	}
	if got.Absent() {
		t.Fatal("a list with jobs is absent")
	}
	if !jobs.Build(nil).Absent() {
		t.Fatal("no visible job still draws the section")
	}
}
