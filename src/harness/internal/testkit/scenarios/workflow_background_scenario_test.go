//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The background workflow scenarios of DH-S-58 step 58.5, authored in DH-S-52
// (implementation-plan Stage 5.8; DH-D-PTC-6, DH-ADR-29, INV-M5-8): a workflow
// call in the job form returns a job id at once, the job owns the hosting
// call's token until it settles or is stopped, and a later call presenting
// that token is refused.

// jobTokenRejected is the closed code a call presenting a token its job no
// longer holds is refused with (scriptwire.TokenRejected).
const jobTokenRejected = "tools/token-rejected"

// jobMemberLine is a member's start line in a background workflow's job output.
var jobMemberLine = regexp.MustCompile(`(?m)member \d+ started`)

// recordsOf is evs as the log records the DH-E-PTC helpers read.
func recordsOf(evs []protocol.Event) []tools3Record {
	out := make([]tools3Record, 0, len(evs))
	for _, e := range evs {
		out = append(out, tools3Record{Seq: e.Seq, Type: e.Type, Payload: string(e.Data)})
	}
	return out
}

// jobMisses is what keeps job from having been registered (of kind, when set;
// for the hosting call, when set) and settled once with status (and cause, when
// set) in recs.
func jobMisses(recs []tools3Record, job, kind, hosting, status, cause string) []string {
	var out []string
	if job == "" {
		return []string{fmt.Sprintf("no job id to look for (want a job settled %s)", status)}
	}
	registered, settled := 0, 0
	for _, r := range recs {
		var p struct {
			JobID    string `json:"jobId"`
			Kind     string `json:"kind"`
			ToolCall struct {
				CallID string `json:"callId"`
			} `json:"toolCall"`
			Status string `json:"status"`
			Cause  string `json:"cause"`
		}
		if (r.Type != "job/registered" && r.Type != "job/settled") || json.Unmarshal([]byte(r.Payload), &p) != nil || p.JobID != job {
			continue
		}
		if r.Type == "job/registered" {
			registered++
			if kind != "" && p.Kind != kind {
				out = append(out, fmt.Sprintf("job %s is of kind %q, want %q", job, p.Kind, kind))
			}
			if hosting != "" && p.ToolCall.CallID != hosting {
				out = append(out, fmt.Sprintf("job %s is of call %q, want the hosting call %q", job, p.ToolCall.CallID, hosting))
			}
			continue
		}
		settled++
		if p.Status != status || (cause != "" && p.Cause != cause) {
			out = append(out, fmt.Sprintf("job %s settled %s (cause %q), want %s (cause %q)", job, p.Status, p.Cause, status, cause))
		}
	}
	if registered != 1 || settled != 1 {
		out = append(out, fmt.Sprintf("job %s has %d job/registered and %d job/settled records, want one each", job, registered, settled))
	}
	return out
}

// workflowJobMisses is what keeps the session's one workflow run from having
// started in the job form as job, of hosting (when set), and ended with stop,
// every started member with an ending.
func workflowJobMisses(recs []tools3Record, job, hosting, stop string) []string {
	run := ptcOf(recs)
	out := run.endProblems(stop, "")
	switch {
	case run.start == nil:
		return append(out, "no workflow/run-start")
	case !run.start.Background || run.start.JobID != job:
		out = append(out, fmt.Sprintf("workflow/run-start has background %v and job %q, want true and %q", run.start.Background, run.start.JobID, job))
	case hosting != "" && run.start.HostingCall != hosting:
		out = append(out, fmt.Sprintf("workflow/run-start names hosting call %q, the turn printed %q", run.start.HostingCall, hosting))
	}
	return out
}

// ptc6Inputs are DH-E-PTC-6's operator commands besides ptcHost's.
type ptc6Inputs struct{ run, output, stop, late, hostKill, resume string }

// ptc6Preflight checks what the run needs before any host starts: every
// operator input and the signed-in route's model.
func ptc6Preflight(t *testing.T) (ptc6Inputs, string) {
	t.Helper()
	in := ptc6Inputs{
		run:      need(t, "DSH_SCENARIO_PTC6_RUN", "command running the turn that starts the background workflow in {mode}"),
		output:   need(t, "DSH_SCENARIO_PTC6_OUTPUT", "command printing job {job}'s output"),
		stop:     need(t, "DSH_SCENARIO_PTC6_STOP", "command killing job {job}"),
		late:     need(t, "DSH_SCENARIO_PTC6_LATE", "command making one tool call with the token kept in {kept}"),
		hostKill: need(t, "DSH_SCENARIO_PTC6_HOSTKILL", "command killing the host without a signal it can handle"),
		resume:   need(t, "DSH_SCENARIO_PTC6_RESUME", "command resuming {session} and waiting for its turn"),
	}
	return in, claudeCodeRoute.model(t)
}

// TestBackgroundWorkflowObservedThenStopped: a background workflow observed,
// then stopped, then outlived by its host (areas/ptc-workflow.md DH-E-PTC-6;
// DH-D-PTC-6). Run in DH-S-58 step 58.5; authored in DH-S-52.
//
// Given a route that starts a background workflow of four slow members, when
// (1) "stop": the turn ends, the job's output is read and the job is killed,
// then the call returned a job id while the members ran, the output shows
// member lines, workflow/run-start names the job, the run ends cancelled with
// every member ended, job/settled (the completion notice, in the parent
// session's log) says killed, a later call with the job's token is refused
// tools/token-rejected and no process remains; when (2) "host-kill": the host
// is killed while the job runs, started again and the session resumed, then the run ends interrupted, the job is settled
// failed with cause host-exit and its token is refused.
//
// Inputs: DSH_SCENARIO_PTC6_RUN over {home}, {pids}, {kept}, {mode}, {route}
// and {model} runs the turn, keeps the hosting call's tool endpoint and token in
// {kept}, and prints "session=<id>", "job=<job id>" and "workflow=<hosting call
// id>"; DSH_SCENARIO_PTC6_OUTPUT and _STOP over {job}; DSH_SCENARIO_PTC6_LATE
// over {kept} prints the reply of one tool call with the kept token;
// DSH_SCENARIO_PTC6_HOSTKILL; DSH_SCENARIO_PTC6_RESUME over {session}; and ptcHost's.
//
//dsh:scenario DH-E-PTC-6
func TestBackgroundWorkflowObservedThenStopped(t *testing.T) {
	in, model := ptc6Preflight(t)
	dir := t.TempDir()
	vars := map[string]string{"home": filepath.Join(dir, "home"), "pids": filepath.Join(dir, "pids"),
		"route": claudeCodeRoute.ID, "model": model}
	host := ptcHost(t, vars)
	for _, mode := range []string{"stop", "host-kill"} {
		kept, err := os.MkdirTemp("", "dsh-ptc6-"+mode+"-")
		if err != nil {
			t.Fatal(err)
		}
		// The kept token is a credential while the job lives.
		t.Cleanup(func() { _ = os.RemoveAll(kept) })
		v := map[string]string{"home": vars["home"], "route": vars["route"], "model": model, "mode": mode,
			"pids": filepath.Join(vars["pids"], mode), "kept": kept}
		if err := os.MkdirAll(v["pids"], 0o700); err != nil {
			t.Fatal(err)
		}
		id, out := s39Session(t, mode+": the turn starting the background workflow", expand(in.run, v))
		v["session"], v["job"] = id, s39Field(out, "job")
		hosting := s39Field(out, "workflow")
		if v["job"] == "" {
			t.Fatalf("%s: the workflow call returned no job id:\n%s", mode, out)
		}
		if r := ptcOf(tools3Log(t, expand(host.log, v))); r.end != nil {
			t.Errorf("%s: the run ended %q with its turn, want its members running in the job", mode, r.end.Stop)
		}
		stop, status, cause := "cancelled", "killed", ""
		if mode == "stop" {
			if shown := s39Step(t, "read the job's output", expand(in.output, v)); !jobMemberLine.MatchString(shown) {
				t.Errorf("stop: job %s's output shows no member line:\n%s", v["job"], shown)
			}
			s39Step(t, "stop the job", expand(in.stop, v))
		} else {
			stop, status, cause = "interrupted", "failed", "host-exit"
			s39Step(t, "kill the host", expand(in.hostKill, v))
			startShell(t, expand(host.start, v))
			s39Step(t, "resume the session", expand(in.resume, v))
		}
		if late := s39Step(t, mode+": a later call with the job's token", expand(in.late, v)); !strings.Contains(late, jobTokenRejected) {
			t.Errorf("%s: the later call with job %s's token was not refused %s:\n%s", mode, v["job"], jobTokenRejected, late)
		}
		recs := tools3Log(t, expand(host.log, v))
		misses := workflowJobMisses(recs, v["job"], hosting, stop)
		misses = append(misses, jobMisses(recs, v["job"], "workflow", hosting, status, cause)...)
		if n := len(ptcOf(recs).starts); n != 4 {
			misses = append(misses, fmt.Sprintf("%d members started, want 4", n))
		}
		for _, m := range misses {
			t.Errorf("%s: %s", mode, m)
		}
		s39NoSurvivors(t, mode, expand(host.ps, v), host.kill, v)
	}
}

// uiwork2Item is one stopped item as the two tabs show it.
type uiwork2Item struct {
	// ID is the subagent's session or the job's id.
	ID string `json:"id"`
	// Running is the state each tab showed while it ran, tab 1 first; Stopped
	// what each shows after the stop from tab 1.
	Running []string `json:"running"`
	Stopped []string `json:"stopped"`
}

// uiwork2Report is what DSH_SCENARIO_UIWORK2_UI writes per phase.
type uiwork2Report struct {
	Session  string      `json:"session"`
	Subagent uiwork2Item `json:"subagent"`
	Command  uiwork2Item `json:"command"`
	Workflow uiwork2Item `json:"workflow"`
	// NextTurn is the reply of the turn after the stops.
	NextTurn string `json:"nextTurn"`
	// LateReply is the reply to a later call presenting the workflow job's token.
	LateReply string `json:"lateReply"`
	// Fourth is the background job running when the host is killed.
	Fourth string `json:"fourth"`
	// Survivors are the pids of the items' child processes left after the stops.
	Survivors []int `json:"survivors"`
	// After the restart: the fourth job's state, cause and whether "outcome
	// unknown" shows; every item still shown running.
	FourthShown   string   `json:"fourthShown"`
	FourthCause   string   `json:"fourthCause"`
	FourthUnknown bool     `json:"fourthUnknown"`
	ShownRunning  []string `json:"shownRunning"`
}

// uiwork2Misses is what the two reports show against DH-E-UIWORK-2's
// expectations.
func uiwork2Misses(before, after uiwork2Report) []string {
	var out []string
	if before.Session == "" {
		out = append(out, "the report names no session")
	}
	for _, it := range []struct {
		name, want string
		item       uiwork2Item
	}{{"subagent", "cancelled", before.Subagent}, {"background command", "killed", before.Command}, {"background workflow", "killed", before.Workflow}} {
		switch {
		case it.item.ID == "":
			out = append(out, it.name+": not shown")
		case len(it.item.Running) != 2 || it.item.Running[0] == "" || it.item.Running[1] == "":
			out = append(out, fmt.Sprintf("%s %s: shown running as %q, want it in both tabs", it.name, it.item.ID, it.item.Running))
		}
		if len(it.item.Stopped) != 2 || it.item.Stopped[0] != it.want || it.item.Stopped[1] != it.want {
			out = append(out, fmt.Sprintf("%s %s: shown %q after the stop, want %s in both tabs", it.name, it.item.ID, it.item.Stopped, it.want))
		}
	}
	if !strings.Contains(strings.ToLower(before.NextTurn), "stop") {
		out = append(out, fmt.Sprintf("the next turn does not mention the stop: %q", before.NextTurn))
	}
	if !strings.Contains(before.LateReply, jobTokenRejected) {
		out = append(out, fmt.Sprintf("the later call with the workflow job's token was not refused %s: %q", jobTokenRejected, before.LateReply))
	}
	for _, pid := range before.Survivors {
		out = append(out, fmt.Sprintf("child process %d remains after the stops", pid))
	}
	if before.Fourth == "" {
		out = append(out, "no fourth background job ran when the host was killed")
	}
	if after.FourthShown != "failed" || after.FourthCause != "host-exit" || !after.FourthUnknown {
		out = append(out, fmt.Sprintf("after the restart the fourth job shows %q, cause %q, outcome unknown %v; want failed, host-exit, true", after.FourthShown, after.FourthCause, after.FourthUnknown))
	}
	if len(after.ShownRunning) > 0 {
		out = append(out, fmt.Sprintf("after the restart %q still show running", after.ShownRunning))
	}
	return out
}

// TestPersonStopsSubagentJobAndWorkflow is the DH-E-UIWORK-2 scenario
// (docs/harness/areas/ui-work.md; DH-D-UIWORK-6, DH-D-PTC-6). Run in DH-S-58
// step 58.5 in the pinned Chromium; authored in DH-S-52.
//
// Given the built dsh web, standard preset, on a fresh home under
// DSH_SCENARIO_UIWORK2_LAYER, two tabs on one session,
// When the operator command, phase "before-restart", has the model start (a) a
// subagent, (b) a background command, (c) a background workflow with two
// members, stops each from tab 1's jobs list, sends the next turn, makes a later
// call with the workflow job's token and starts a fourth background job; then
// the host is killed (the forced rung alone) and restarted and the command,
// phase "after-restart", reads both tabs,
// Then each item appears in both tabs; after the stops the subagent's turn is
// cancelled, the command's job killed, the workflow's job killed and its run
// cancelled (the log's workflow/run-start names the job); the next turn
// mentions the stop; the later call is refused tools/token-rejected; no child
// process remains; after the restart the fourth job shows failed, host-exit and
// "outcome unknown", and nothing shows running.
// Cleanup: the hosts stop; the home and workspace are removed by scenario.Run;
// a child process the report names is killed; the kept directory after a
// passed run.
//
// Inputs: DSH_SCENARIO_UIWORK2_LAYER, a layer file over {home}, {route} and
// {model}; DSH_SCENARIO_UIWORK2_UI, a command over {origin}, {workspace},
// {session} ("" before the restart), {phase}, {browser}, {keep} and {out} that
// writes a uiwork2Report to {out}.
//
//dsh:scenario DH-E-UIWORK-2
func TestPersonStopsSubagentJobAndWorkflow(t *testing.T) {
	scenario.Run(t, "DH-E-UIWORK-2", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UIWORK2_LAYER", "DSH_SCENARIO_UIWORK2_UI"},
	}, func(s *scenario.S) {
		info, err := scenario.BrowserPreflight(s.Context())
		if err != nil {
			t.Fatalf("browser preflight: %v", err)
		}
		model := claudeCodeRoute.model(t)
		layer := layerInput(t, "DSH_SCENARIO_UIWORK2_LAYER", "the standard preset on the signed-in route",
			map[string]string{"home": s.Home, "route": claudeCodeRoute.ID, "model": model})
		vars := map[string]string{"workspace": s.Workspace, "browser": info.Path, "keep": keepDir(t, s), "session": ""}
		origin, h, _ := startWebLayer(t, s, layer)
		var before, after uiwork2Report
		s.Cleanup(func() {
			for _, pid := range before.Survivors {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		})
		vars["origin"], vars["phase"] = origin, "before-restart"
		operatorJSON(t, "DSH_SCENARIO_UIWORK2_UI", "starts and stops the three items in two tabs", vars, &before)
		if before.Session == "" {
			t.Fatal("DSH_SCENARIO_UIWORK2_UI named no session")
		}
		killHost(t, h)
		origin, _, _ = startWebLayer(t, s, layer)
		vars["origin"], vars["phase"], vars["session"] = origin, "after-restart", before.Session
		operatorJSON(t, "DSH_SCENARIO_UIWORK2_UI", "reads both tabs after the restart", vars, &after)
		recs := recordsOf(storedHistory(t, s, s.Home, before.Session))
		misses := uiwork2Misses(before, after)
		misses = append(misses, workflowJobMisses(recs, before.Workflow.ID, "", "cancelled")...)
		misses = append(misses, jobMisses(recs, before.Workflow.ID, "workflow", "", "killed", "")...)
		misses = append(misses, jobMisses(recs, before.Command.ID, "", "", "killed", "")...)
		misses = append(misses, jobMisses(recs, before.Fourth, "", "", "failed", "host-exit")...)
		for _, m := range misses {
			t.Error(m)
		}
		t.Logf("evidence: session %s, workflow job %s, command job %s, fourth job %s", before.Session, before.Workflow.ID, before.Command.ID, before.Fourth)
	})
}
