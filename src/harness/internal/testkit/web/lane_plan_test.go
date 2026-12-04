//go:build scenario

package web

import (
	"encoding/json"
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the replay recording's exit_plan_mode call
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

func laneExitPlan(id, call, plan string) vocab.Message {
	args, _ := json.Marshal(map[string]string{"plan": plan})
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.ToolUseBlock(call, "exit_plan_mode", args))
	if err != nil {
		panic(err)
	}
	return m
}

// laneTodo is the model's todo_write call over items, content then status.
func laneTodo(id, call string, items ...string) vocab.Message {
	var todos []map[string]string
	for i := 0; i+1 < len(items); i += 2 {
		todos = append(todos, map[string]string{"content": items[i], "status": items[i+1]})
	}
	args, _ := json.Marshal(map[string]any{"todos": todos})
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.ToolUseBlock(call, "todo_write", args))
	if err != nil {
		panic(err)
	}
	return m
}

// TestLaneLiveStreamAndPlanReview is TC-30's browser half ("Live stream and
// plan review in Chromium", DH-T-UICONV-22) over the shipped web profile: on
// a stored session not yet live, before its first prompt, plan mode is
// entered from the docks (which resumes the session); the model's
// exit_plan_mode is drawn as the plan review card on the live tail, approving
// it ends plan mode, the docks redraw live with plan mode off, and the answer
// after the review streams in without a reload. A second turn's todo_write
// (tool.todo as the web profile mounts it) draws the task list on the live
// docks.
func TestLaneLiveStreamAndPlanReview(t *testing.T) {
	const answer = "Plan approved; starting on the docks."
	r := startLane(t,
		laneExitPlan("m1", "call_plan_1", "# Plan\n\nDraw the docks."),
		laneText("m2", answer),
		laneTodo("m3", "call_todo_1", "Draw the docks", "in_progress", "Test the docks", "pending"),
		laneText("m4", "Tasks written."))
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
	r.send(t, "Write the tasks.")
	r.waitFor(t, "the task list on the live docks", `(() => { const li = [...document.querySelectorAll('#docks-tasks li')]; return li.length === 2 && li[0].dataset.status === 'in_progress' && li[0].textContent.includes('Draw the docks') && li[1].dataset.status === 'pending' && li[1].textContent.includes('Test the docks') })()`)
	r.waitFor(t, "the turn after the tasks to end", idle)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
