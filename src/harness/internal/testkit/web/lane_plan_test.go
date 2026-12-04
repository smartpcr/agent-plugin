//go:build scenario

package web

import (
	"encoding/json"
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the replay recording's exit_plan_mode call
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// planLayer mounts what the docks steer (DH-D-UICONV-7): plan mode with its
// exit_plan_mode review, the goal and the task list.
const planLayer = "    - id: jobs.plan-mode\n      name: jobs.plan-mode\n" +
	"    - id: jobs.goal\n      name: jobs.goal\n" +
	"    - id: tool.todo\n      name: tool.todo\n"

func laneExitPlan(id, call, plan string) vocab.Message {
	args, _ := json.Marshal(map[string]string{"plan": plan})
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.ToolUseBlock(call, "exit_plan_mode", args))
	if err != nil {
		panic(err)
	}
	return m
}

// TestLaneLiveStreamAndPlanReview is TC-30's browser half ("Live stream and
// plan review in Chromium", DH-T-UICONV-22): plan mode is entered from the
// docks, the model's exit_plan_mode is drawn as the plan review card on the
// live tail, approving it ends plan mode, the docks redraw live with plan mode
// off, and the answer after the review streams in without a reload.
func TestLaneLiveStreamAndPlanReview(t *testing.T) {
	const answer = "Plan approved; starting on the docks."
	r := startLaneWith(t, planLayer,
		laneText("m1", "Ready to plan."),
		laneExitPlan("m2", "call_plan_1", "# Plan\n\nDraw the docks."),
		laneText("m3", answer))
	r.open(t)
	r.send(t, "Hello.")
	r.waitFor(t, "the first answer", shows("Ready to plan."))
	r.waitFor(t, "the turn to end", idle)
	r.open(t)
	r.waitFor(t, "the plan dock, off", `document.querySelector('#docks-plan')?.dataset.active === 'false' && !!document.querySelector('#docks-plan-toggle')`)
	if err := r.b.Click("#docks-plan-toggle"); err != nil {
		t.Fatalf("enter plan mode: %v", err)
	}
	r.waitFor(t, "the plan dock, on", `document.querySelector('#docks-plan')?.dataset.active === 'true'`)
	r.send(t, "Plan the docks.")
	approve := `section.ia[data-call="call_plan_1"][data-state="open"] button[id$="-approve"]`
	r.waitFor(t, "the plan review card", `!!document.querySelector('`+approve+`') && !!document.querySelector('section.ia[data-call="call_plan_1"] [id$="-changes"]') && !!document.querySelector('section.ia[data-call="call_plan_1"] button[id$="-dismiss"]')`)
	if _, err := scenario.Eval[bool](r.b, `window.lanePlanKept = true`); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Click(approve); err != nil {
		t.Fatalf("approve the plan: %v", err)
	}
	r.waitFor(t, "plan mode to end on the live docks", `document.querySelector('#docks-plan')?.dataset.active === 'false'`)
	r.waitFor(t, "the answer after the review on the live tail", shows(answer))
	r.waitFor(t, "the turn to end", idle)
	r.waitFor(t, "the same document (no reload)", `window.lanePlanKept === true`)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
