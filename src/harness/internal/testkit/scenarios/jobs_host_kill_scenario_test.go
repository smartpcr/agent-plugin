//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBackgroundJobAcrossHostKill: a real background command is read, stopped
// and accounted for across a host kill (areas/jobs-schedule-goal-plan.md
// DH-E-JOBS-1; DH-D-JOBS-1, -2, -3). Executed in DH-S-39 (step 39.9) once per
// operating system; authored in DH-S-39.
//
// Given an empty home and workspace, profile headless on the real store and the
// real sandbox backend, and the replay provider scripted to call the shell tool in
// the background and then the job tools, when (A) the script reads the job's
// output with job_output and calls job_kill, and (B) while a second job runs the
// host is killed, started again and the session resumed, then in A the log holds
// job/registered then one job/settled with killed and producerReported true and no
// process of the command's tree remains; in B, before the resume the log has no
// job/settled, after it exactly one job/settled with failed and host-exit and one
// notice record. Whether B's child survived the kill is logged as observed, then
// it is killed.
//
// Inputs over {home}, {work}, {pids}, {session} and {pid}: DSH_SCENARIO_JOBS1_START
// starts the headless host; DSH_SCENARIO_JOBS1_RUN with {mode} "kill" (run A,
// waits for the turn) or "host-kill" (run B, returns once the job is registered)
// prints "session=<id>"; DSH_SCENARIO_JOBS1_HOSTKILL kills the host without a
// signal it can handle; DSH_SCENARIO_JOBS1_RESUME resumes {session} and waits for
// its turn; DSH_SCENARIO_JOBS1_NOTICE is the notice's record type; _LOG, _PS,
// _KILL and _STOP are as DH-E-TOOLS-3's.
//
//dsh:scenario DH-E-JOBS-1
func TestBackgroundJobAcrossHostKill(t *testing.T) {
	startT := need(t, "DSH_SCENARIO_JOBS1_START", "command starting the headless host on {home}")
	runT := need(t, "DSH_SCENARIO_JOBS1_RUN", "command running the job turn in {mode}")
	hostKillT := need(t, "DSH_SCENARIO_JOBS1_HOSTKILL", "command killing the host without a signal it can handle")
	resumeT := need(t, "DSH_SCENARIO_JOBS1_RESUME", "command resuming {session}")
	notice := need(t, "DSH_SCENARIO_JOBS1_NOTICE", "the record type of the host-exit notice")
	logT := need(t, "DSH_SCENARIO_JOBS1_LOG", "command printing {session}'s log as JSON lines")
	psT := need(t, "DSH_SCENARIO_JOBS1_PS", "command listing the live processes whose pids are under {pids}")
	killT := need(t, "DSH_SCENARIO_JOBS1_KILL", "command killing {pid}")
	stopT := need(t, "DSH_SCENARIO_JOBS1_STOP", "command stopping the host")
	dir := t.TempDir()
	vars := func(mode string) map[string]string {
		return map[string]string{"home": filepath.Join(dir, "home"), "work": filepath.Join(dir, "work"), "pids": filepath.Join(dir, "pids-"+mode), "mode": mode}
	}
	for _, m := range []string{"kill", "host-kill"} {
		if err := os.MkdirAll(vars(m)["pids"], 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(vars("")["work"], 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = storeStep(t, "stop the host", expand(stopT, vars(""))) })
	startShell(t, expand(startT, vars("")))

	// Run A: read, then job_kill.
	a := vars("kill")
	a["session"], _ = s39Session(t, "run A", expand(runT, a))
	recs := tools3Log(t, expand(logT, a))
	reg, settled := s39Of(recs, "job/registered"), s39Of(recs, "job/settled")
	switch {
	case len(reg) != 1 || len(settled) != 1:
		t.Errorf("run A: %d job/registered and %d job/settled, want one each", len(reg), len(settled))
	case reg[0].Seq > settled[0].Seq:
		t.Errorf("run A: job/settled (seq %d) precedes job/registered (seq %d)", settled[0].Seq, reg[0].Seq)
	case !s39Says(settled[0], "killed") || s39Key(t, settled[0], "producerReported") != true:
		t.Errorf("run A: job/settled is not killed with producerReported true: %s", settled[0].Payload)
	}
	s39NoSurvivors(t, "run A's command tree", expand(psT, a), killT, a)

	// Run B: the host is killed while the job runs.
	b := vars("host-kill")
	b["session"], _ = s39Session(t, "run B", expand(runT, b))
	s39Step(t, "kill the host", expand(hostKillT, b))
	if n := len(s39Of(tools3Log(t, expand(logT, b)), "job/settled")); n != 0 {
		t.Errorf("run B: %d job/settled before the resume, want none", n)
	}
	left := s39Step(t, "list run B's survivors", expand(psT, b))
	t.Logf("run B: processes of the job alive after the host kill (observed, A09): %q", left)
	startShell(t, expand(startT, b))
	s39Step(t, "resume run B's session", expand(resumeT, b))
	recs = tools3Log(t, expand(logT, b))
	settled = s39Of(recs, "job/settled")
	if len(settled) != 1 || !s39Says(settled[0], "failed", "host-exit") {
		t.Errorf("run B: job/settled after the resume %v, want one failed with host-exit", settled)
	}
	if n := len(s39Of(recs, notice)); n != 1 {
		t.Errorf("run B: %d %s records after the resume, want one", n, notice)
	}
	for _, p := range tools3Process.FindAllStringSubmatch(left, -1) {
		_, _ = storeStep(t, "kill survivor "+p[1], expand(killT, map[string]string{"pid": p[1]}))
	}
}
