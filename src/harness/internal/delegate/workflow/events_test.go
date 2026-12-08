package workflow_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

func must(d event.Draft, err error) event.Draft {
	if err != nil {
		panic(err)
	}
	return d
}

func stamp(t *testing.T, seq int, d event.Draft) event.Event {
	t.Helper()
	r, err := d.Stamp(event.Seq(seq), int64(seq))
	if err != nil {
		t.Fatal(err)
	}
	return event.Of(r)
}

func fold(evs ...event.Event) workflow.Runs {
	var s workflow.Runs
	for _, ev := range evs {
		s, _ = workflow.ApplyRuns(s, ev)
	}
	return s
}

// TestClosersEndOpenRunsInterrupted: a run a dead host left open is closed on
// resume with its open member unknown and the run interrupted, cleanup
// incomplete; a settled run gets nothing.
func TestClosersEndOpenRunsInterrupted(t *testing.T) {
	meta := workflow.Meta{Name: "n", Description: "d"}
	evs := []event.Event{
		stamp(t, 1, must(workflow.RunStartType.Draft(workflow.RunStart{RunID: "wf-a", HostingCall: "c1", Meta: meta, Interpreter: "bash", ScriptSHA256: "ab"}))),
		stamp(t, 2, must(workflow.MemberStartType.Draft(workflow.MemberStart{RunID: "wf-a", Member: workflow.Member{Seq: 1, Child: "s-c1"}}))),
		stamp(t, 3, must(workflow.MemberStartType.Draft(workflow.MemberStart{RunID: "wf-a", Member: workflow.Member{Seq: 2, Child: "s-c2"}}))),
		stamp(t, 4, must(workflow.MemberEndType.Draft(workflow.MemberEnd{RunID: "wf-a", Member: workflow.Member{Seq: 2, Child: "s-c2", Outcome: workflow.MemberCompleted}}))),
		stamp(t, 5, must(workflow.RunStartType.Draft(workflow.RunStart{RunID: "wf-b", HostingCall: "c2", Meta: meta, Interpreter: "bash", ScriptSHA256: "ab"}))),
		stamp(t, 6, must(workflow.RunEndType.Draft(workflow.RunEnd{RunID: "wf-b", Stop: workflow.StopCompleted, Cleanup: workflow.Cleanup{State: workflow.CleanupComplete}}))),
	}
	s := fold(evs...)
	if open := s.Open(); len(open) != 1 || open[0].ID != "wf-a" || len(open[0].Members) != 2 {
		t.Fatalf("open %+v", open)
	}
	ds, err := workflow.Closers(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 || ds[0].Type() != "workflow/member-end" || ds[1].Type() != "workflow/run-end" {
		t.Fatalf("closers %v", ds)
	}
	for i, d := range ds {
		evs = append(evs, stamp(t, 7+i, d))
	}
	s = fold(evs...)
	row, _ := s.Run("wf-a")
	if row.State != workflow.StateSettled || row.Stop != workflow.StopInterrupted || row.Cleanup.State != workflow.CleanupIncomplete {
		t.Fatalf("row %+v", row)
	}
	if row.Members[0].Outcome != workflow.MemberUnknown || row.Members[1].Outcome != workflow.MemberCompleted {
		t.Fatalf("members %+v", row.Members)
	}
	if again, _ := workflow.Closers(s); len(again) != 0 {
		t.Fatalf("closers of a closed fold: %v", again)
	}
	// A replayed run-start does not open the run again.
	if _, changed := workflow.ApplyRuns(s, evs[0]); changed {
		t.Fatal("a duplicate run-start changed the fold")
	}
}

// DH-D-PTC-6: a background run's run-start names its job and the
// workflow.runs row carries it, the key the run node and the jobs list share;
// a run-start that is background without a job, or names a job without being
// background, is refused.
func TestBackgroundRunRowCarriesItsJob(t *testing.T) {
	meta := workflow.Meta{Name: "n", Description: "d"}
	start := workflow.RunStart{RunID: "wf-j", HostingCall: "c1", Meta: meta, Interpreter: "bash", ScriptSHA256: "ab", Background: true, JobID: "workflow-1"}
	s := fold(stamp(t, 1, must(workflow.RunStartType.Draft(start))))
	row, ok := s.Run("wf-j")
	if !ok || !row.Background || row.JobID != "workflow-1" || row.State != workflow.StateRunning {
		t.Fatalf("row %+v", row)
	}
	for _, bad := range []workflow.RunStart{{Background: true}, {JobID: "workflow-1"}} {
		bad.RunID, bad.HostingCall, bad.Interpreter, bad.ScriptSHA256 = "wf-x", "c1", "bash", "ab"
		if _, err := workflow.RunStartType.Draft(bad); err == nil {
			t.Errorf("run-start %+v was accepted", bad)
		}
	}
}
