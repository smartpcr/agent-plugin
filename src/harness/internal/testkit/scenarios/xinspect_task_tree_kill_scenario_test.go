//go:build scenario

package scenarios

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The parts of the timeline payloads the scenario reads.
type (
	xinspect2Task struct {
		ID     string `json:"id"`
		Parent string `json:"parent"`
		Title  string `json:"title"`
		Weight int    `json:"weight"`
		Status string `json:"status"`
	}
	xinspect2Tree struct {
		Tree struct {
			ID    string          `json:"id"`
			Tasks []xinspect2Task `json:"tasks"`
		} `json:"tree"`
	}
	xinspect2Request struct {
		Level  int    `json:"level"`
		Start  int64  `json:"start"`
		End    int64  `json:"end"`
		System string `json:"system"`
		Prompt string `json:"prompt"`
	}
	xinspect2Attempt struct {
		RequestSeq int64  `json:"request_seq"`
		Outcome    string `json:"outcome"`
	}
)

// TestTaskTreeSurvivesAKillAndReportsAreLogged is the DH-E-XINSPECT-2 scenario
// (docs/harness/areas/x-inspector-timeline.md; DH-D-XINSPECT-4,
// DH-D-XINSPECT-5; run in DH-S-58 step 58.15): a real model plans with the task
// tree, the tree survives a host kill, and a timed report is logged before it
// is sent.
//
// Given the built dsh on a scratch home and workspace, the signed-in
// claude-code route, and a layer that mounts the x.timeline bundle with reports
// on and an interval of one minute,
// When (1) the model is asked for a task of four steps whose second one runs a
// long shell command; (2) the host is killed during that step and a new host on
// the same home resumes the session; (3) the work goes on past one minute,
// Then (1) the log holds a tree of at least four tasks, one of them active, and
// no todo_write call; (2) the history read back begins with the one before the
// kill, and its last tree is the same; (3) each timeline/report-attempt follows
// the one timeline/report-request it names, with the whole prompt in the
// request, no request has two attempts, no interval has two requests, and one
// report was answered.
//
// Preflight: service:model-route-claude-code, one tiny completion
// (xmiscModelPreflight), which records "fail (preflight: ...)"; an input the
// run lacks records "dropped" (m5Input, D-M5-5).
// Cleanup: the hosts stop with the test and scenario.Run removes the home and
// workspace; on failure the histories and the home's database are kept.
//
// The design's When (4), a person's priority and pause in the panel, and its
// check of the provider's traffic through a recording proxy are not driven
// here: the panel has no surface to drive yet. The process test of
// internal/x/timeline/report counts the requests a model receives.
//
// Inputs: DSH_SCENARIO_XINSPECT2_LAYER, a layer template over {route} and
// {workspace} that registers the route, selects the SQLite store, enables the
// shell tool and mounts x.timeline.tree and x.timeline.reports with reports
// true and interval 1m; DSH_SCENARIO_PREFLIGHT_LAYER;
// DSH_SCENARIO_CLAUDE_CODE_MODEL.
//
//dsh:scenario DH-E-XINSPECT-2
func TestTaskTreeSurvivesAKillAndReportsAreLogged(t *testing.T) {
	r := claudeCodeRoute
	scenario.Run(t, "DH-E-XINSPECT-2", scenario.Needs{
		Bin: true, Deadline: 45 * time.Minute,
		Env: []string{"DSH_SCENARIO_XINSPECT2_LAYER", "DSH_SCENARIO_PREFLIGHT_LAYER", "DSH_SCENARIO_" + r.Input + "_MODEL"},
	}, func(s *scenario.S) {
		model := m5Input(t, svcClaudeCodeRoute, "DSH_SCENARIO_"+r.Input+"_MODEL", "the model of the signed-in route")
		xmiscModelPreflight(t, s.Bin, model)
		keepDatabase(s, s.Home)

		layer := writeLayer(t, layerInput(t, "DSH_SCENARIO_XINSPECT2_LAYER", "a layer over {route} and {workspace} with the x.timeline bundle, reports on, interval 1m",
			map[string]string{"workspace": filepath.ToSlash(s.Workspace), "route": r.ID}))
		args := []string{"--home", s.Home, "--layer", layer}
		route := &protocol.ModelRoute{Provider: r.ID, Model: model}

		// (1) The model plans, and starts the second step.
		h1 := startSDK(t, s.Bin, nil, args)
		session := h1.createIn(t, route, s.Workspace, "workspace-write")
		h1.prompt(t, session, "Do this task in four steps, one after the other, and keep your task tree up to date as you go. "+
			"Step 1: write the word one to a file step1.txt. "+
			"Step 2: use the shell tool to run exactly this command and wait for it to finish: sleep 90. "+
			"Step 3: write the word three to a file step3.txt. "+
			"Step 4: list the files and say done.")
		waitUntil(t, 10*time.Minute, "a tree and a durable tool/call running sleep 90", func() bool {
			evs := h1.history(t, session)
			return len(ofType(evs, "timeline/tree")) > 0 && anyHolds(ofType(evs, "tool/call"), "sleep 90")
		})
		before := h1.history(t, session)
		keepEvents(t, "history before the kill", before)
		planned := xinspect2Last(t, before)
		active := 0
		for _, task := range planned.Tree.Tasks {
			if task.Status == "active" {
				active++
			}
		}
		if len(planned.Tree.Tasks) < 4 || active == 0 {
			t.Errorf("(1) the tree has %d tasks, %d active, want at least 4 with one active: %+v", len(planned.Tree.Tasks), active, planned)
		}
		kill(t, h1)
		t.Logf("evidence: DH-E-XINSPECT-2 (1) killed the host in step 2 at %d events, tree %+v", len(before), planned)

		// (2) The next host reads the same tree from the log.
		h2 := startSDK(t, s.Bin, nil, args)
		resume(t, h2, session, route, true)
		opened := h2.history(t, session)
		samePrefix(t, "(2) the history after the restart", before, opened)
		if got := xinspect2Last(t, opened); !reflect.DeepEqual(got, planned) {
			t.Errorf("(2) the tree after the restart = %+v, want %+v", got, planned)
		}

		// (3) The work goes on past one interval.
		h2.runPrompt(t, session, "The program was restarted. Read your task tree and finish the steps that are left, step 2 included.", 15*time.Minute)
		waitUntil(t, 5*time.Minute, "an answered report", func() bool {
			return len(ofType(h2.history(t, session), "timeline/report")) > 0
		})
		after := h2.history(t, session)
		keepEvents(t, "history after the reports", after)
		if anyHolds(ofType(after, "tool/call"), "todo_write") {
			t.Error("the model called todo_write while the task tree was on")
		}
		xinspect2Reports(t, after)
	})
}

// xinspect2Last is the last tree written in evs.
func xinspect2Last(t *testing.T, evs []protocol.Event) xinspect2Tree {
	t.Helper()
	trees := ofType(evs, "timeline/tree")
	if len(trees) == 0 {
		t.Fatal("the log holds no timeline/tree record")
	}
	return xinspect2Decode[xinspect2Tree](t, trees[len(trees)-1])
}

func xinspect2Decode[T any](t *testing.T, e protocol.Event) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(e.Data, &v); err != nil {
		t.Fatalf("%s at %d: %v", e.Type, e.Seq, err)
	}
	return v
}

// xinspect2Reports checks that every report call is in the log before it was
// settled, once, and that no interval was requested twice: a window ends later
// than the last one asked for, and starts no earlier than the last one answered
// ends (a failed or interrupted window is covered by the next report).
func xinspect2Reports(t *testing.T, evs []protocol.Event) {
	t.Helper()
	open := map[int64]xinspect2Request{}
	asked, saved := map[int]int64{}, map[int]int64{}
	requests, answered := 0, 0
	for _, e := range ofType(evs, "timeline/report-request", "timeline/report-attempt") {
		if e.Type == "timeline/report-request" {
			q := xinspect2Decode[xinspect2Request](t, e)
			if q.System == "" || q.Prompt == "" {
				t.Errorf("(3) the request at %d does not hold its whole prompt: %+v", e.Seq, q)
			}
			if q.End <= asked[q.Level] || q.Start < saved[q.Level] {
				t.Errorf("(3) the request at %d reports level %d from %d to %d again: asked to %d, answered to %d", e.Seq, q.Level, q.Start, q.End, asked[q.Level], saved[q.Level])
			}
			requests++
			asked[q.Level], open[e.Seq] = q.End, q
			continue
		}
		a := xinspect2Decode[xinspect2Attempt](t, e)
		q, ok := open[a.RequestSeq]
		if !ok {
			t.Errorf("(3) the attempt at %d names request %d, which is not logged before it or already has its attempt", e.Seq, a.RequestSeq)
		}
		delete(open, a.RequestSeq)
		if a.Outcome == "ok" {
			answered++
			saved[q.Level] = q.End
		}
	}
	if answered == 0 {
		t.Error("(3) no report was answered")
	}
	t.Logf("evidence: DH-E-XINSPECT-2 (3) %d report requests, %d answered, %d still open", requests, answered, len(open))
}
