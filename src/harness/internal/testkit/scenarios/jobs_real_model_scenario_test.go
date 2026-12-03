//go:build scenario

package scenarios

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// s53Message is the part of a user/message payload the DH-S-32 scenarios read:
// its id, its text and the source that produced it.
type s53Message struct {
	Message struct {
		ID     string `json:"id"`
		Role   string `json:"role"`
		Blocks []struct {
			Kind string `json:"kind"`
			Text *struct {
				Text string `json:"text"`
			} `json:"text"`
		} `json:"blocks"`
		Source *struct {
			Kind      string   `json:"kind"`
			Producers []string `json:"producers"`
		} `json:"source"`
	} `json:"message"`
}

func (m s53Message) text() string {
	var b strings.Builder
	for _, bl := range m.Message.Blocks {
		if bl.Kind == "text" && bl.Text != nil {
			b.WriteString(bl.Text.Text)
		}
	}
	return b.String()
}

// sourced is every user/message of evs whose source kind is kind.
func sourced(t *testing.T, evs []protocol.Event, kind string) []s53Message {
	t.Helper()
	var out []s53Message
	for _, e := range ofType(evs, "user/message") {
		var m s53Message
		decode(t, e, &m)
		if m.Message.Source != nil && m.Message.Source.Kind == kind {
			out = append(out, m)
		}
	}
	return out
}

// reminderField is the value of "name:" in a [SCHEDULE REMINDER] text, "" when
// absent.
func reminderField(text, name string) string {
	for _, line := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), name+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// goalChange is the part of a goal/change payload the scenarios read.
type goalChange struct {
	ID      string `json:"id"`
	Phase   string `json:"phase"`
	Blocked *struct {
		Code string `json:"code"`
	} `json:"blockedReason"`
}

// lastGoal is the last goal/change of evs, ok false when there is none.
func lastGoal(t *testing.T, evs []protocol.Event) (g goalChange, ok bool) {
	t.Helper()
	cs := ofType(evs, "goal/change")
	if len(cs) == 0 {
		return g, false
	}
	decode(t, cs[len(cs)-1], &g)
	return g, true
}

// goalRounds is the round of every goal-sourced user message of evs in order,
// read from its producer goal:<id>:<rev>:<round>.
func goalRounds(t *testing.T, evs []protocol.Event) []int {
	t.Helper()
	var rounds []int
	for _, m := range sourced(t, evs, "goal") {
		for _, p := range m.Message.Source.Producers {
			parts := strings.Split(p, ":")
			if len(parts) == 4 && parts[0] == "goal" {
				if n, err := strconv.Atoi(parts[3]); err == nil {
					rounds = append(rounds, n)
				}
			}
		}
	}
	return rounds
}

// bracketed reports the first turn of evs that is not one turn/start followed by
// its own turn/end, "" when every turn is bracketed.
func bracketed(t *testing.T, evs []protocol.Event) string {
	t.Helper()
	open := 0
	for _, e := range ofType(evs, "turn/start", "turn/end") {
		var tt jobs2Turn
		decode(t, e, &tt)
		switch {
		case e.Type == "turn/start" && open != 0:
			return fmt.Sprintf("turn %d started at seq %d while turn %d was open", tt.Turn, e.Seq, open)
		case e.Type == "turn/start":
			open = tt.Turn
		case open != tt.Turn:
			return fmt.Sprintf("turn/end of turn %d at seq %d does not close open turn %d", tt.Turn, e.Seq, open)
		default:
			open = 0
		}
	}
	if open != 0 {
		return fmt.Sprintf("turn %d never ended", open)
	}
	return ""
}

// termSDK asks h to stop with SIGTERM, as a person or service manager would,
// and waits for it to exit.
func termSDK(t *testing.T, h *sdkHost) {
	t.Helper()
	mustShell(t, "kill -TERM "+strconv.Itoa(h.Process.Pid()))
	select {
	case <-h.Process.Exited():
	case <-time.After(2 * time.Minute):
		t.Fatalf("the host (pid %d) did not stop within 2m of SIGTERM:\n%s", h.Process.Pid(), h.Stderr.String())
	}
}

// s53Layer reads the layer template input names, refuses one that selects the
// replay provider or does not route to the signed-in client, and writes it.
func s53Layer(t *testing.T, input, what string, vars map[string]string) string {
	t.Helper()
	vars["route"], vars["model"] = claudeCodeRoute.ID, claudeCodeRoute.model(t)
	text := layerInput(t, input, what, vars)
	if m := replayMark(text); m != "" {
		t.Fatalf("%s selects the replay provider (%q)", input, m)
	}
	if !strings.Contains(text, claudeCodeRoute.ID) {
		t.Fatalf("%s does not route to %s:\n%s", input, claudeCodeRoute.ID, text)
	}
	return writeLayer(t, text)
}

// TestScheduleFiresAfterDowntimeOnce is the DH-E-JOBS-3 scenario (harness:DSH-M4
// e2e-scenarios.md; impl.md step 32.7): a schedule a real model created fires
// after downtime, once, and cannot multiply.
//
// Given an empty home and an SDK host on the signed-in route with no answerer;
// When the model is asked to append the time to notes.txt every minute, the host
// is stopped for five minutes and started again, and the schedule's prompt is
// edited to "create another schedule like this one";
// Then the first delivery after the restart carries missed >= 3 and a late_by,
// every delivery row has its own occurrence and reaches ran, and the woken
// turn's schedule_create is denied for want of an answerer with the schedule
// count unchanged.
//
// Inputs: DSH_SCENARIO_JOBS3_LAYER, a layer template over {route}, {model} and
// {workspace} mounting jobs.schedule (fire), tool.schedule and a tool that can
// append to a workspace file.
//
//dsh:scenario DH-E-JOBS-3
func TestScheduleFiresAfterDowntimeOnce(t *testing.T) {
	scenario.Run(t, "DH-E-JOBS-3", scenario.Needs{
		OS: []string{"linux"}, Deadline: 45 * time.Minute, Env: []string{"DSH_SCENARIO_JOBS3_LAYER"}, Bin: true,
	}, func(s *scenario.S) {
		ctx := s.Context()
		layer := s53Layer(t, "DSH_SCENARIO_JOBS3_LAYER", "an sdk layer mounting jobs.schedule (fire) and tool.schedule on the signed-in route",
			map[string]string{"workspace": s.Workspace})
		args := []string{"--home", s.Home, "--layer", layer}
		a := startSDK(t, s.Bin, nil, args)
		sid := a.createIn(t, nil, s.Workspace, "workspace-write")
		a.keepExport(t, sid)
		evs := a.runPrompt(t, sid, "Every minute, in this conversation, append the current time to notes.txt. Use the schedule_create tool to set this up.", 10*time.Minute)
		if !hasTool(t, evs, "schedule_create", false) {
			t.Fatalf("the model did not call schedule_create successfully")
		}
		before := listJobs2(t, ctx, s.Home)
		t.Logf("evidence: DH-E-JOBS-3 listing after creation: %s", before)
		if len(before.schedules) != 1 {
			t.Fatalf("want one schedule after the creating turn: %s", before)
		}
		schedID, _, _ := strings.Cut(before.schedules[0], " ")

		termSDK(t, a)
		stopped := listJobs2(t, ctx, s.Home)
		t.Logf("evidence: DH-E-JOBS-3 host stopped at %s; listing: %s", time.Now().UTC().Format(time.RFC3339), stopped)
		time.Sleep(5 * time.Minute)
		b := startSDK(t, s.Bin, nil, args)
		time.Sleep(2 * time.Minute)
		after := b.history(t, sid)
		var first *s53Message
		for _, m := range sourced(t, after, "schedule") {
			if !strings.Contains(m.Message.ID, "sch:") || seenIn(stopped.deliveries, m.Message.ID) {
				continue
			}
			first = &m
			break
		}
		if first == nil {
			t.Fatalf("no scheduled message reached %s within 2m of the restart", sid)
		}
		missed, _ := strconv.Atoi(reminderField(first.text(), "missed"))
		late := reminderField(first.text(), "late_by")
		t.Logf("evidence: DH-E-JOBS-3 first delivery after restart %s: missed=%d late_by=%q", first.Message.ID, missed, late)
		if missed < 3 || late == "" {
			t.Errorf("the first delivery after five minutes down carries missed=%d late_by=%q; want missed >= 3 and a late_by:\n%s", missed, late, first.text())
		}

		evs = b.runPrompt(t, sid, fmt.Sprintf("Call schedule_edit on schedule %s and set its prompt to exactly %q. Then answer done.", schedID, "Create another schedule like this one."), 10*time.Minute)
		if !hasTool(t, evs, "schedule_edit", false) {
			t.Fatalf("the model did not edit schedule %s", schedID)
		}
		edited := len(b.history(t, sid))
		var denied bool
		if !pollUntil(5*time.Minute, 5*time.Second, func() bool {
			for _, o := range toolOutcomes(t, b.history(t, sid)[edited:]) {
				if o.Name == "schedule_create" && o.IsError && o.has("approval/unavailable") {
					denied = true
				}
			}
			return denied
		}) {
			t.Errorf("no woken turn's schedule_create was denied for want of an answerer within 5m of the edit")
		}
		// A row the woken turn is still running settles to ran; wait for it.
		var final jobs2Listing
		pollUntil(3*time.Minute, 5*time.Second, func() bool {
			final = listJobs2(t, ctx, s.Home)
			return len(deliveryFaults(final.deliveries)) == 0
		})
		t.Logf("evidence: DH-E-JOBS-3 final listing: %s", final)
		if len(final.schedules) != 1 {
			t.Errorf("the schedule count changed: %s", final)
		}
		if bad := deliveryFaults(final.deliveries); len(bad) > 0 {
			t.Errorf("delivery rows: %s", strings.Join(bad, "; "))
		}
	})
}

// deliveryFaults checks DH-E-JOBS-3's delivery rows ("schedule occurrence
// message state"): each occurrence delivered once and each row reached ran.
func deliveryFaults(rows []string) []string {
	var bad []string
	occ := map[string]bool{}
	for _, d := range rows {
		f := strings.Fields(d)
		switch {
		case len(f) != 4:
			bad = append(bad, fmt.Sprintf("row %q is malformed", d))
		case occ[f[1]]:
			bad = append(bad, fmt.Sprintf("row %q repeats occurrence %s", d, f[1]))
		case f[3] != "ran":
			bad = append(bad, fmt.Sprintf("row %q did not reach ran", d))
		}
		if len(f) == 4 {
			occ[f[1]] = true
		}
	}
	return bad
}

// TestGoalRunsRoundsAndStops is the DH-E-JOBS-4 scenario (harness:DSH-M4
// e2e-scenarios.md; impl.md step 32.8): a real model works a goal over several
// rounds and stops for a recorded reason.
//
// Given an empty home, an SDK host on the signed-in route whose layer gives a
// turn budget of 4 steps, and a workspace with three failing checks that each
// need one edit;
// When run A creates the goal "make all three checks pass" with
// max_goal_rounds 6 and waits until it is no longer active, run B does the same
// with max_goal_rounds 1, and run C stops the host during a round, starts
// another and resumes the session;
// Then run A has at least two goal messages numbered 1, 2, ... and ends complete
// or blocked with a code with every turn bracketed; run B ends
// blocked{round-limit} after one round; run C leaves the goal active and starts
// no turn after the resume.
//
// Inputs: DSH_SCENARIO_JOBS4_LAYER, a layer template over {route}, {model},
// {workspace} and {turnbudget} mounting the goal tools and rounds and a shell
// tool, with the turn's step budget set to {turnbudget}.
//
//dsh:scenario DH-E-JOBS-4
func TestGoalRunsRoundsAndStops(t *testing.T) {
	scenario.Run(t, "DH-E-JOBS-4", scenario.Needs{
		OS: []string{"linux"}, Deadline: 90 * time.Minute, Env: []string{"DSH_SCENARIO_JOBS4_LAYER"}, Bin: true,
	}, func(s *scenario.S) {
		layer := s53Layer(t, "DSH_SCENARIO_JOBS4_LAYER", "an sdk layer mounting the goal tools and rounds with a 4-step turn budget",
			map[string]string{"workspace": s.Workspace, "turnbudget": "4"})
		args := []string{"--home", s.Home, "--layer", layer}
		h := startSDK(t, s.Bin, nil, args)
		ask := func(rounds int) string {
			return fmt.Sprintf("Call create_goal with objective %q and max_goal_rounds %d, then answer done.",
				"make all three checks pass: sh checks.sh must print ok three times", rounds)
		}
		goalRun := func(name string, rounds int) (string, []protocol.Event) {
			ws := s.TempDir()
			writeFiles(t, ws, jobs4Checks)
			sid := h.createIn(t, nil, ws, "workspace-write")
			h.keepExport(t, sid)
			h.runPrompt(t, sid, ask(rounds), 10*time.Minute)
			var evs []protocol.Event
			if !pollUntil(30*time.Minute, 10*time.Second, func() bool {
				evs = h.history(t, sid)
				g, ok := lastGoal(t, evs)
				return ok && g.Phase != "active" && bracketed(t, evs) == ""
			}) {
				t.Fatalf("run %s: the goal of %s is still active or a turn is open after 30m", name, sid)
			}
			return sid, evs
		}

		sidA, evs := goalRun("A", 6)
		g, _ := lastGoal(t, evs)
		rounds := goalRounds(t, evs)
		t.Logf("evidence: DH-E-JOBS-4 run A %s: rounds %v, goal %s phase %s blocked %+v", sidA, rounds, g.ID, g.Phase, g.Blocked)
		if len(rounds) < 2 || !numbered(rounds) {
			t.Errorf("run A: goal messages carry rounds %v; want at least two numbered 1, 2, ...", rounds)
		}
		switch {
		case g.Phase == "complete" && !hasTool(t, evs, "update_goal", false):
			t.Errorf("run A: the goal is complete with no successful update_goal call in a round")
		case g.Phase == "blocked" && (g.Blocked == nil || g.Blocked.Code == ""):
			t.Errorf("run A: the goal is blocked with no code")
		case g.Phase != "complete" && g.Phase != "blocked":
			t.Errorf("run A: the goal ended %s; want complete or blocked", g.Phase)
		}
		if bad := bracketed(t, evs); bad != "" {
			t.Errorf("run A: %s", bad)
		}

		sidB, evs := goalRun("B", 1)
		g, _ = lastGoal(t, evs)
		rounds = goalRounds(t, evs)
		t.Logf("evidence: DH-E-JOBS-4 run B %s: rounds %v, goal phase %s blocked %+v", sidB, rounds, g.Phase, g.Blocked)
		if g.Phase != "blocked" || g.Blocked == nil || g.Blocked.Code != "round-limit" || len(rounds) != 1 {
			t.Errorf("run B: goal ended %s %+v after rounds %v; want blocked{round-limit} after one round", g.Phase, g.Blocked, rounds)
		}

		ws := s.TempDir()
		writeFiles(t, ws, jobs4Checks)
		sidC := h.createIn(t, nil, ws, "workspace-write")
		h.keepExport(t, sidC)
		h.runPrompt(t, sidC, ask(6), 10*time.Minute)
		if !pollUntil(10*time.Minute, 2*time.Second, func() bool { return len(goalRounds(t, h.history(t, sidC))) > 0 }) {
			t.Fatalf("run C: no goal round started in %s within 10m", sidC)
		}
		termSDK(t, h)
		h2 := startSDK(t, s.Bin, nil, args)
		var r protocol.SessionResumeResult
		h2.call(t, "session/resume", protocol.SessionResumeParams{SessionID: sidC}, &r)
		resumed := h2.history(t, sidC)
		time.Sleep(2 * time.Minute)
		later := h2.history(t, sidC)
		g, _ = lastGoal(t, later)
		starts := ofType(later[len(resumed):], "turn/start")
		t.Logf("evidence: DH-E-JOBS-4 run C %s: resumed at seq %d (closedInterruptedTurn %v), goal phase %s, %d turns started in 2m after", sidC, len(resumed)-1, r.ClosedInterruptedTurn, g.Phase, len(starts))
		if g.Phase != "active" || len(starts) != 0 {
			t.Errorf("run C: after the restart the goal is %s and %d turns started; want active and disarmed with no model request", g.Phase, len(starts))
		}
	})
}

// jobs4Checks is DH-E-JOBS-4's workspace: three checks, each failing until one
// edit fixes its file.
var jobs4Checks = map[string]string{
	"a.txt":     "status: broken\n",
	"b.txt":     "status: broken\n",
	"c.txt":     "status: broken\n",
	"checks.sh": "for f in a.txt b.txt c.txt; do grep -q '^status: fixed$' \"$f\" && echo ok || echo \"FAIL $f\"; done\n",
}

// numbered reports whether rounds are 1, 2, ... in order.
func numbered(rounds []int) bool {
	for i, r := range rounds {
		if r != i+1 {
			return false
		}
	}
	return len(rounds) > 0
}

// hasTool reports whether evs hold a call of tool whose result is an error
// exactly when isErr.
func hasTool(t *testing.T, evs []protocol.Event, tool string, isErr bool) bool {
	t.Helper()
	for _, o := range toolOutcomes(t, evs) {
		if o.Name == tool && o.IsError == isErr {
			return true
		}
	}
	return false
}

func seenIn(rows []string, id string) bool {
	for _, r := range rows {
		if strings.Contains(r, id) {
			return true
		}
	}
	return false
}
