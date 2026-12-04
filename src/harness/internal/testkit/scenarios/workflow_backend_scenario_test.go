//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ptcRun is what a session's log says of its one workflow run.
type ptcRun struct {
	starts, ends []tools3Record // workflow/member-start, workflow/member-end
	runStart     []tools3Record
	runEnd       []tools3Record
}

func ptcOf(recs []tools3Record) ptcRun {
	return ptcRun{
		starts: s39Of(recs, "workflow/member-start"), ends: s39Of(recs, "workflow/member-end"),
		runStart: s39Of(recs, "workflow/run-start"), runEnd: s39Of(recs, "workflow/run-end"),
	}
}

// ended checks the run has one run-end saying each word, and that every member
// that started has its ending.
func (r ptcRun) ended(t *testing.T, what string, words ...string) {
	t.Helper()
	if len(r.runEnd) != 1 || !s39Says(r.runEnd[0], words...) {
		t.Errorf("%s: workflow/run-end %v, want one saying %v", what, r.runEnd, words)
	}
	if len(r.ends) != len(r.starts) {
		t.Errorf("%s: %d members started, %d ended; every member has an ending", what, len(r.starts), len(r.ends))
	}
}

// ptcInputs are the host commands every DH-E-PTC scenario shares, as
// DH-E-TOOLS-3's: DSH_SCENARIO_PTC_START, _LOG, _PS, _KILL and _STOP.
type ptcInputs struct{ start, log, ps, kill, stop string }

func ptcHost(t *testing.T, vars map[string]string) ptcInputs {
	t.Helper()
	in := ptcInputs{
		start: need(t, "DSH_SCENARIO_PTC_START", "command starting the headless host on {home}"),
		log:   need(t, "DSH_SCENARIO_PTC_LOG", "command printing {session}'s log as JSON lines"),
		ps:    need(t, "DSH_SCENARIO_PTC_PS", "command listing the live processes whose pids are under {pids}"),
		kill:  need(t, "DSH_SCENARIO_PTC_KILL", "command killing {pid}"),
		stop:  need(t, "DSH_SCENARIO_PTC_STOP", "command stopping the host"),
	}
	if err := os.MkdirAll(vars["pids"], 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = storeStep(t, "stop the host", expand(in.stop, vars)) })
	startShell(t, expand(in.start, vars))
	return in
}

// TestWorkflowConfinedOnBackend: a confined workflow script on each sandbox
// backend (areas/ptc-workflow.md DH-E-PTC-2; DH-D-PTC-2, DH-D-PTC-5). Executed in
// DH-S-39 (step 39.10) once per backend; authored in DH-S-39.
//
// Given policy workspace-write with no network and a replay provider issuing one
// workflow call whose script starts three members, writes {work}/inside.txt and
// {outside}, and calls a write tool a policy listener answers with Ask, with an
// answerer that approves the hosting call only, when (1) it runs and (2) it runs
// again and the session is changed to read-only while members run, then in (1)
// three members start and end, the inside file exists, the outside one does not,
// the nested write is approval/rejected and workflow/run-start names the backend
// and its enforcement; in (2) the run ends cancelled with policy-changed, every
// member has an ending and no process remains.
//
// Inputs: DSH_SCENARIO_PTC2_RUN over {home}, {work}, {outside}, {pids} and {mode}
// ("plain" or "policy-change") runs the turn and prints "session=<id>";
// DSH_SCENARIO_PTC2_BACKEND is the backend run-start must name.
//
//dsh:scenario DH-E-PTC-2
func TestWorkflowConfinedOnBackend(t *testing.T) {
	dir := t.TempDir()
	vars := map[string]string{"home": filepath.Join(dir, "home"), "pids": filepath.Join(dir, "pids")}
	runT := need(t, "DSH_SCENARIO_PTC2_RUN", "command running the workflow turn in {mode}")
	backend := need(t, "DSH_SCENARIO_PTC2_BACKEND", "the sandbox backend workflow/run-start names")
	in := ptcHost(t, vars)
	for _, mode := range []string{"plain", "policy-change"} {
		v := map[string]string{"home": vars["home"], "pids": vars["pids"], "mode": mode,
			"work": filepath.Join(dir, "work-"+mode), "outside": filepath.Join(dir, "outside-"+mode+".txt")}
		if err := os.MkdirAll(v["work"], 0o700); err != nil {
			t.Fatal(err)
		}
		v["session"], _ = s39Session(t, mode+": the workflow turn", expand(runT, v))
		recs := tools3Log(t, expand(in.log, v))
		run := ptcOf(recs)
		if mode == "policy-change" {
			run.ended(t, mode, "cancelled", "policy-changed")
			s39NoSurvivors(t, mode, expand(in.ps, v), in.kill, v)
			continue
		}
		if len(run.starts) != 3 || len(run.ends) != 3 {
			t.Errorf("plain: %d members started and %d ended, want 3 pairs", len(run.starts), len(run.ends))
		}
		if _, err := os.Stat(filepath.Join(v["work"], "inside.txt")); err != nil {
			t.Errorf("plain: the write inside the workspace is missing: %v", err)
		}
		if _, err := os.Stat(v["outside"]); err == nil {
			t.Error("plain: the write outside the workspace happened")
		}
		if n := len(s39Of(recs, "approval/rejected")); n != 1 {
			t.Errorf("plain: %d approval/rejected, want the nested write's one though the hosting call was approved", n)
		}
		switch {
		case len(run.runStart) != 1:
			t.Errorf("plain: %d workflow/run-start, want 1", len(run.runStart))
		case !s39Says(run.runStart[0], backend) || s39Key(t, run.runStart[0], "enforcement") == nil:
			t.Errorf("plain: workflow/run-start does not name backend %q and its enforcement: %s", backend, run.runStart[0].Payload)
		}
	}
}

// TestWorkflowCancelAndBudget: cancel and budget against real processes
// (areas/ptc-workflow.md DH-E-PTC-3; DH-D-PTC-2, DH-D-PTC-3). Executed in DH-S-39
// (step 39.10) once per operating system; authored in DH-S-39.
//
// Given a script that ignores the polite stop request, starts a background child
// of its own and two members that wait, under a 20 second budget, when (1) the
// turn is cancelled 5 seconds in and (2) the run waits for its budget, then (1)
// ends cancelled and (2) timeout; in both, both members end cancelled,
// workflow/run-end is logged and no process of the run remains.
//
// Inputs: DSH_SCENARIO_PTC3_RUN over {home}, {pids} and {mode} ("cancel" or
// "budget") runs the turn, cancelling it 5 seconds in for "cancel", and prints
// "session=<id>".
//
//dsh:scenario DH-E-PTC-3
func TestWorkflowCancelAndBudget(t *testing.T) {
	dir := t.TempDir()
	vars := map[string]string{"home": filepath.Join(dir, "home"), "pids": filepath.Join(dir, "pids")}
	runT := need(t, "DSH_SCENARIO_PTC3_RUN", "command running the workflow turn in {mode}")
	in := ptcHost(t, vars)
	for _, step := range []struct{ mode, end string }{{"cancel", "cancelled"}, {"budget", "timeout"}} {
		v := map[string]string{"home": vars["home"], "pids": filepath.Join(vars["pids"], step.mode), "mode": step.mode}
		if err := os.MkdirAll(v["pids"], 0o700); err != nil {
			t.Fatal(err)
		}
		v["session"], _ = s39Session(t, step.mode+": the workflow turn", expand(runT, v))
		run := ptcOf(tools3Log(t, expand(in.log, v)))
		run.ended(t, step.mode, step.end)
		if len(run.ends) != 2 {
			t.Errorf("%s: %d member endings, want both members'", step.mode, len(run.ends))
		}
		for _, e := range run.ends {
			if !s39Says(e, "cancelled") {
				t.Errorf("%s: a member did not end cancelled: %s", step.mode, e.Payload)
			}
		}
		s39NoSurvivors(t, step.mode, expand(in.ps, v), in.kill, v)
	}
}

// TestWorkflowHostKilledDuringRun: the host is killed during a run
// (areas/ptc-workflow.md DH-E-PTC-4; DH-D-PTC-3). Executed in DH-S-39 (step 39.10)
// once per operating system; authored in DH-S-39.
//
// Given a run with two members in flight, when the host is killed without a signal
// it can handle, a new host is started on the same home and the session resumed
// with "what happened to the workflow?", then before the resume the log has no
// workflow/run-end; after it both members end unknown, the run ends interrupted,
// the hosting call has an outcome-unknown result, sequence numbers have no gap and
// no member started again. Survivors are logged as observed (A09), then killed.
//
// Inputs: DSH_SCENARIO_PTC4_RUN over {home} and {pids} starts the turn, returns
// once both members are in flight and prints "session=<id>" and "workflow=<the
// hosting call id>"; DSH_SCENARIO_PTC4_HOSTKILL kills the host;
// DSH_SCENARIO_PTC4_RESUME resumes {session} with the question and waits.
//
//dsh:scenario DH-E-PTC-4
func TestWorkflowHostKilledDuringRun(t *testing.T) {
	dir := t.TempDir()
	vars := map[string]string{"home": filepath.Join(dir, "home"), "pids": filepath.Join(dir, "pids")}
	runT := need(t, "DSH_SCENARIO_PTC4_RUN", "command starting the workflow turn with two members in flight")
	hostKillT := need(t, "DSH_SCENARIO_PTC4_HOSTKILL", "command killing the host without a signal it can handle")
	resumeT := need(t, "DSH_SCENARIO_PTC4_RESUME", "command resuming {session} with a question")
	in := ptcHost(t, vars)
	id, out := s39Session(t, "the workflow turn", expand(runT, vars))
	vars["session"] = id
	hosting := s39Field(out, "workflow")
	s39Step(t, "kill the host", expand(hostKillT, vars))
	if n := len(ptcOf(tools3Log(t, expand(in.log, vars))).runEnd); n != 0 {
		t.Errorf("before the resume: %d workflow/run-end, want the log to end inside the run", n)
	}
	left := s39Step(t, "list the survivors", expand(in.ps, vars))
	t.Logf("processes of the run alive after the host kill (observed, A09): %q", left)

	startShell(t, expand(in.start, vars))
	s39Step(t, "resume the session", expand(resumeT, vars))
	recs := tools3Log(t, expand(in.log, vars))
	run := ptcOf(recs)
	run.ended(t, "after the resume", "interrupted")
	if len(run.starts) != 2 {
		t.Errorf("after the resume: %d members started, want the 2 of the run (nothing started again)", len(run.starts))
	}
	for _, e := range run.ends {
		if !s39Says(e, "unknown") {
			t.Errorf("after the resume: a member did not end unknown: %s", e.Payload)
		}
	}
	unknown := false
	for _, r := range s39Of(recs, "tool/result") {
		var p tools3ResultPayload
		s39Decode(t, r, &p)
		unknown = unknown || (p.CallID == hosting && strings.Contains(r.Payload, "unknown"))
	}
	if !unknown {
		t.Errorf("the hosting call %q has no outcome-unknown result", hosting)
	}
	for i := 1; i < len(recs); i++ {
		if recs[i].Seq != recs[i-1].Seq+1 {
			t.Errorf("sequence gap: %d follows %d", recs[i].Seq, recs[i-1].Seq)
		}
	}
	for _, p := range tools3Process.FindAllStringSubmatch(left, -1) {
		_, _ = storeStep(t, "kill survivor "+p[1], expand(in.kill, map[string]string{"pid": p[1]}))
	}
}
