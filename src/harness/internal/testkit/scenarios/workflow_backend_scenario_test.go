//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The parts of the workflow/* payloads the DH-E-PTC scenarios read, as
// internal/delegate/workflow/events.go writes them (RunStart, MemberStart,
// MemberEnd, RunEnd; ptc-workflow.md sec. 6.2). The scenarios read the log, not
// the package (scenarioimport).
type (
	// ptcSandbox is the sandbox block of both run records. workflow/run-start
	// carries the mode alone: it is flushed before the process starts, when no
	// confinement is confirmed yet. workflow/run-end repeats the mode and adds
	// the backend and enforcement the launch was confirmed under.
	ptcSandbox struct {
		Mode        string `json:"mode"`
		Backend     string `json:"backend"`
		Enforcement string `json:"enforcement"`
	}
	ptcRunStart struct {
		RunID       string     `json:"runId"`
		HostingCall string     `json:"hostingCall"`
		Sandbox     ptcSandbox `json:"sandbox"`
		// Background and JobID are set on a run started in the job form
		// (DH-D-PTC-6); the job owns the hosting call's token.
		Background bool   `json:"background"`
		JobID      string `json:"jobId"`
	}
	ptcMember struct {
		RunID  string `json:"runId"`
		Member struct {
			Seq     int    `json:"seq"`
			Outcome string `json:"outcome"`
		} `json:"member"`
	}
	ptcRunEnd struct {
		RunID   string     `json:"runId"`
		Stop    string     `json:"stop"`
		Cause   string     `json:"cause"`
		Sandbox ptcSandbox `json:"sandbox"`
	}
)

// ptcPolicyChanged is the cause of a run cancelled because its session's sandbox
// mode narrowed (engine.ErrPolicyChanged), written verbatim to workflow/run-end.
const ptcPolicyChanged = "policy-changed: the session's sandbox mode narrowed during the run"

// ptcMode is the sandbox mode DH-E-PTC-2's policy asks for and both of its runs
// start under; the policy-change run is cancelled when the session leaves it.
const ptcMode = "workspace-write"

// ptcRun is what a session's log says of its one workflow run.
type ptcRun struct {
	start    *ptcRunStart
	end      *ptcRunEnd
	starts   []ptcMember // workflow/member-start, in log order
	ends     []ptcMember // workflow/member-end, in log order
	problems []string    // records that do not belong to one well-formed run
}

// ptcOf reads the run of recs: one run-start, then each member's start before its
// one ending, all of the started run and before its one run-end.
func ptcOf(recs []tools3Record) ptcRun {
	var r ptcRun
	bad := func(f string, a ...any) { r.problems = append(r.problems, fmt.Sprintf(f, a...)) }
	started, ended := map[int]bool{}, map[int]bool{}
	ofRun := func(rec tools3Record, id string) bool {
		switch {
		case r.start == nil:
			bad("%s at seq %d comes before workflow/run-start", rec.Type, rec.Seq)
		case id != r.start.RunID:
			bad("%s at seq %d is of run %q, not %q", rec.Type, rec.Seq, id, r.start.RunID)
		case r.end != nil:
			bad("%s at seq %d comes after workflow/run-end", rec.Type, rec.Seq)
		default:
			return true
		}
		return false
	}
	for _, rec := range recs {
		if !strings.HasPrefix(rec.Type, "workflow/") {
			continue
		}
		var p any
		switch rec.Type {
		case "workflow/run-start":
			p = new(ptcRunStart)
		case "workflow/member-start", "workflow/member-end":
			p = new(ptcMember)
		case "workflow/run-end":
			p = new(ptcRunEnd)
		default:
			continue
		}
		if err := json.Unmarshal([]byte(rec.Payload), p); err != nil {
			bad("decoding the %s payload at seq %d: %v", rec.Type, rec.Seq, err)
			continue
		}
		switch p := p.(type) {
		case *ptcRunStart:
			if r.start != nil {
				bad("a second workflow/run-start at seq %d", rec.Seq)
				continue
			}
			r.start = p
		case *ptcMember:
			if !ofRun(rec, p.RunID) {
				continue
			}
			seq := p.Member.Seq
			if rec.Type == "workflow/member-start" {
				if started[seq] {
					bad("member %d started again at seq %d", seq, rec.Seq)
				}
				started[seq] = true
				r.starts = append(r.starts, *p)
				continue
			}
			switch {
			case !started[seq]:
				bad("member %d ends at seq %d without having started", seq, rec.Seq)
			case ended[seq]:
				bad("member %d ends a second time at seq %d", seq, rec.Seq)
			}
			ended[seq] = true
			r.ends = append(r.ends, *p)
		case *ptcRunEnd:
			if ofRun(rec, p.RunID) {
				r.end = p
			}
		}
	}
	return r
}

// endProblems is what keeps the run from having ended with stop (any stop when
// empty) and, when cause is set, that cause: its record problems, a missing
// run-end, and a started member with no ending.
func (r ptcRun) endProblems(stop, cause string) []string {
	out := slices.Clone(r.problems)
	switch {
	case r.end == nil:
		out = append(out, "no workflow/run-end")
	case stop != "" && r.end.Stop != stop:
		out = append(out, fmt.Sprintf("the run ended %q, want %q", r.end.Stop, stop))
	case cause != "" && r.end.Cause != cause:
		out = append(out, fmt.Sprintf("the run's cause is %q, want %q", r.end.Cause, cause))
	}
	for _, s := range r.starts {
		if !slices.ContainsFunc(r.ends, func(e ptcMember) bool { return e.Member.Seq == s.Member.Seq }) {
			out = append(out, fmt.Sprintf("member %d started and has no ending", s.Member.Seq))
		}
	}
	return out
}

// ended fails the scenario for each of endProblems.
func (r ptcRun) ended(t *testing.T, what, stop, cause string) {
	t.Helper()
	for _, p := range r.endProblems(stop, cause) {
		t.Errorf("%s: %s", what, p)
	}
}

// outcomes fails the scenario for each member ending other than want.
func (r ptcRun) outcomes(t *testing.T, what, want string) {
	t.Helper()
	for _, e := range r.ends {
		if e.Member.Outcome != want {
			t.Errorf("%s: member %d ended %q, want %q", what, e.Member.Seq, e.Member.Outcome, want)
		}
	}
}

// sandboxProblems is what keeps the run from having been confined as asked:
// workflow/run-start must carry the requested mode, and workflow/run-end the
// same mode with the confirmed backend and an enforcement a confining backend
// can have ("full" or "partial"). An empty backend is a problem, as are a
// missing record and a run-end with no sandbox block.
func (r ptcRun) sandboxProblems(mode, backend string) []string {
	var out []string
	switch {
	case r.start == nil:
		out = append(out, "no workflow/run-start")
	case r.start.Sandbox.Mode != mode:
		out = append(out, fmt.Sprintf("workflow/run-start carries sandbox mode %q, want %q", r.start.Sandbox.Mode, mode))
	}
	if r.end == nil {
		return append(out, "no workflow/run-end to name the confirmed backend")
	}
	s := r.end.Sandbox
	if s == (ptcSandbox{}) {
		// A run whose launch was never confirmed ends with no sandbox block.
		return append(out, fmt.Sprintf("workflow/run-end has no sandbox block (the run ended %q with cause %q), want mode %q and backend %q with its enforcement",
			r.end.Stop, r.end.Cause, mode, backend))
	}
	if s.Mode != mode {
		out = append(out, fmt.Sprintf("workflow/run-end carries sandbox mode %q, want %q", s.Mode, mode))
	}
	if s.Backend == "" || s.Backend != backend || (s.Enforcement != "full" && s.Enforcement != "partial") {
		out = append(out, fmt.Sprintf("workflow/run-end names backend %q with enforcement %q, want %q and its enforcement (full or partial)", s.Backend, s.Enforcement, backend))
	}
	return out
}

// confined fails the scenario for each of sandboxProblems.
func (r ptcRun) confined(t *testing.T, what, mode, backend string) {
	t.Helper()
	for _, p := range r.sandboxProblems(mode, backend) {
		t.Errorf("%s: %s", what, p)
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
// the nested write is the one approval/decided rejected; in (2) the run ends
// cancelled with policy-changed, every member has an ending and no process
// remains. In both, workflow/run-start carries the mode workspace-write and
// workflow/run-end names the backend and its enforcement: the confinement is
// confirmed only once the launch reports ready, after run-start is durable.
//
// Inputs: DSH_SCENARIO_PTC2_RUN over {home}, {work}, {outside}, {pids} and {mode}
// ("plain" or "policy-change") runs the turn and prints "session=<id>";
// DSH_SCENARIO_PTC2_BACKEND is the backend run-end must name.
//
//dsh:scenario DH-E-PTC-2
func TestWorkflowConfinedOnBackend(t *testing.T) {
	dir := t.TempDir()
	vars := map[string]string{"home": filepath.Join(dir, "home"), "pids": filepath.Join(dir, "pids")}
	runT := need(t, "DSH_SCENARIO_PTC2_RUN", "command running the workflow turn in {mode}")
	backend := need(t, "DSH_SCENARIO_PTC2_BACKEND", "the sandbox backend workflow/run-end names")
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
		run.confined(t, mode, ptcMode, backend)
		if mode == "policy-change" {
			run.ended(t, mode, "cancelled", ptcPolicyChanged)
			s39NoSurvivors(t, mode, expand(in.ps, v), in.kill, v)
			continue
		}
		run.ended(t, mode, "", "")
		if len(run.starts) != 3 {
			t.Errorf("plain: %d members started, want 3", len(run.starts))
		}
		if _, err := os.Stat(filepath.Join(v["work"], "inside.txt")); err != nil {
			t.Errorf("plain: the write inside the workspace is missing: %v", err)
		}
		if _, err := os.Stat(v["outside"]); err == nil {
			t.Error("plain: the write outside the workspace happened")
		}
		// A verdict is one approval/decided record whose outcome names it; the
		// approval/* codes are the nested tool result's (areas/tools.md, stage 4).
		rejected := 0
		for _, r := range s39Of(recs, "approval/decided") {
			var d struct {
				Outcome string `json:"outcome"`
			}
			if s39Decode(t, r, &d); d.Outcome == "rejected" {
				rejected++
			}
		}
		if rejected != 1 {
			t.Errorf("plain: %d approval/decided records rejected, want the nested write's one though the hosting call was approved", rejected)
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
		run.ended(t, step.mode, step.end, "")
		if len(run.starts) != 2 {
			t.Errorf("%s: %d members started, want both", step.mode, len(run.starts))
		}
		run.outcomes(t, step.mode, "cancelled")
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
	if r := ptcOf(tools3Log(t, expand(in.log, vars))); r.end != nil {
		t.Errorf("before the resume: workflow/run-end %+v, want the log to end inside the run", *r.end)
	}
	left := s39Step(t, "list the survivors", expand(in.ps, vars))
	t.Logf("processes of the run alive after the host kill (observed, A09): %q", left)

	startShell(t, expand(in.start, vars))
	s39Step(t, "resume the session", expand(resumeT, vars))
	recs := tools3Log(t, expand(in.log, vars))
	run := ptcOf(recs)
	run.ended(t, "after the resume", "interrupted", "")
	if len(run.starts) != 2 {
		t.Errorf("after the resume: %d members started, want the 2 of the run (nothing started again)", len(run.starts))
	}
	run.outcomes(t, "after the resume", "unknown")
	if run.start != nil && run.start.HostingCall != hosting {
		t.Errorf("workflow/run-start names hosting call %q, the turn printed %q", run.start.HostingCall, hosting)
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
