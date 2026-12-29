//go:build scenario

package web

import (
	"context"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the replay recording's assistant messages the lane answers with
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneS48WorkInsert turns delegation and workflows on with items of the
// release catalogue alone (optional.yml), so the test also runs on the
// installed release candidate (LaneBinEnv): the subagent manager, the
// workflow engine and its `workflow` tool, and the delegation tool and agent
// controls as children of the standard preset.
const laneS48WorkInsert = "    - id: subagents\n      name: subagent.manager\n" +
	"    - id: workflow.engine\n      name: workflow.engine\n" +
	"    - id: workflow.tools\n      name: workflow.tools\n" +
	"- id: preset.standard\n  merge:\n    children:\n      subagent.tools: {}\n      tool.subagent: {}\n"

// laneSandboxProbe gives the start-up sandbox probe a minute (sandbox-ssh.md
// sec. 6.2, local.Config ProbeTimeout). The gate runs the Windows and WSL
// lanes at once, and on a host that loaded the restricted-token probe can pass
// its 5 s default (DH-S-47 s47-win-1); dsh then starts with no confining
// backend and refuses the workflow's read-only command
// (sandbox/unavailable), which is not what this lane is about. The setting
// is the operator's, as DH-S-47 s47-win-2 uses it; every wait of the lane is
// unchanged.
const laneSandboxProbe = "- id: sandbox.local\n  merge:\n    probeTimeout: 60000000000\n"

// dock keeps the session panel docked and reopens the session.
func (r *laneRun) dock(t *testing.T) {
	t.Helper()
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.waitFor(t, "the panel's keep-docked form", laneReady+`!!document.querySelector('#session-panel form.sp-dock')`)
	if code, err := scenario.Eval[int](r.b, `(async () => { const f = document.querySelector('#session-panel form.sp-dock'); return (await fetch(f.action, {method: 'POST', body: new URLSearchParams(new FormData(f)), credentials: 'same-origin', redirect: 'manual'})).status; })()`); err != nil || code >= 400 {
		t.Fatalf("keep docked: %d %v", code, err)
	}
	r.open(t)
	r.waitFor(t, "the docked panel", laneReady+`document.getElementById('session-panel')?.hasAttribute('data-docked')`)
}

// cardOutput opens the output of call's tool card and returns its text once
// drawn, for a failure's report.
func (r *laneRun) cardOutput(t *testing.T, call string) string {
	t.Helper()
	out := `document.querySelector('.tc[data-call="` + call + `"] details.tc-output')`
	if _, err := scenario.Eval[bool](r.b, `(() => { const d = `+out+`; if (d) d.open = true; return !!d; })()`); err != nil {
		return err.Error()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var text string
	scenario.Poll(ctx, func() bool {
		s, err := scenario.Eval[string](r.b, `(`+out+`?.querySelector('.tc-lazy') ?? `+out+`)?.textContent ?? ''`)
		text = strings.TrimSpace(s)
		return err == nil && text != ""
	})
	return text
}

// TestLaneS48SessionWork is the DH-S-48 work session (impl.md 48.14, 48.15)
// on the shipped delegation and workflow items: the model delegates to a
// subagent that runs on the session's own route and waits for its answer; the
// Subagents section lists the child, completed, and its link opens the
// child's session with that answer; then the model runs a foreground
// workflow that would run for minutes, and the person stops it from its node.
// No tripwire fires.
func TestLaneS48SessionWork(t *testing.T) {
	besideAnother(t)
	const childAnswer = "The lane child's answer is 48."
	const reported = "The helper reported its answer."
	r := startLaneEdits(t, laneS48WorkInsert, laneSandboxProbe, nil,
		[][]vocab.Message{{laneText("c1", childAnswer)}},
		laneToolUse("m1", "call_lane_sub", "subagent", map[string]any{
			"description": "answer for the lane", "prompt": "Give the lane child's answer.", "name": "helper", "wait": true,
		}),
		laneText("m2", reported),
		laneLongWorkflow("m3", "call_lane_wf"))
	r.dock(t)

	// The subagent: started by the model, waited for, listed completed.
	r.send(t, "Delegate the answer to a helper.")
	r.waitFor(t, "the model's answer after the child's", shows(reported)+` && `+idle)
	r.waitFor(t, "the delegation's tool card", `!!document.querySelector('.tc[data-call="call_lane_sub"]')`)
	member := `[...document.querySelectorAll('section.work-tree li.wt-node')].find((n) => n.querySelector('.wt-name')?.textContent === 'helper')`
	r.waitFor(t, "the helper in the Subagents section, completed", `(() => { const n = `+member+`; return !!n && n.dataset.state === 'completed' && !n.querySelector('form.wt-stop') && !document.querySelector('section.work-tree').hidden; })()`)
	link, err := scenario.Eval[string](r.b, `new URL(`+member+`.querySelector('a.wt-name').href).pathname`)
	if err != nil || link == "" {
		t.Fatalf("the helper's node links nowhere (%q, %v)", link, err)
	}
	if err := r.b.Navigate(r.proxy.URL() + link); err != nil {
		t.Fatalf("open the helper's session: %v", err)
	}
	r.waitFor(t, "the helper's session with its answer", shows(childAnswer))
	r.open(t)
	r.waitFor(t, "the parent's transcript after the reopen", shows(reported))

	// The workflow: run by the model in the foreground, stopped from its node.
	r.send(t, "Run the long workflow.")
	node := `#transcript details.wr[data-node="workflow-run"]`
	state := `document.querySelector('` + node + `')?.dataset.state`
	r.waitFor(t, "the workflow's node past its start", `(`+state+` ?? 'starting') !== 'starting'`)
	if s, err := scenario.Eval[string](r.b, state); err != nil || s != "running" {
		t.Fatalf("the workflow is %q (%v), not running; its call's output: %q", s, err, r.cardOutput(t, "call_lane_wf"))
	}
	r.waitFor(t, "the running workflow's node with its Stop", `!!document.querySelector('`+node+`[data-state="running"] form.wr-stop button')`)
	r.keep(t)
	if err := r.b.Click(node + `[data-state="running"] form.wr-stop button`); err != nil {
		t.Fatalf("stop the workflow: %v", err)
	}
	r.waitFor(t, "the workflow's node to end", `!['starting', 'running', 'stopping'].includes(`+state+` ?? 'running')`)
	if s, err := scenario.Eval[string](r.b, state); err != nil || s != "cancelled" {
		t.Fatalf("the stopped workflow ended %q (%v), not cancelled; its call's output: %q", s, err, r.cardOutput(t, "call_lane_wf"))
	}
	r.waitFor(t, "the workflow's node to end cancelled", `(() => { const n = document.querySelector('`+node+`'); return !!n && n.dataset.state === 'cancelled' && !n.querySelector('form.wr-stop'); })()`)
	r.waitFor(t, "the cancelled turn to end", idle)
	r.kept(t, "the workflow's stop")
	if n, err := scenario.Eval[float64](r.b, `document.querySelectorAll('`+node+`').length`); err != nil || n != 1 {
		t.Errorf("workflow nodes: %v (%v), want one", n, err)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
