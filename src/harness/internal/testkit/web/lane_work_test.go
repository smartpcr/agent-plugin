//go:build scenario

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the replay recording's assistant messages (vocab.RestoreMessage, ToolUseBlock) the lane answers with
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneWorkInsert mounts what the lane's work views stop: the testhook job tool
// (testkit_job, a real job in the registry the Background jobs section reads)
// and the workflow engine with its `workflow` tool. A job needs a controller
// on its owner's scope chain, so it also makes tool.jobs a child of the
// session's preset, as the shipped standard preset does: the item after the
// insert list merges it into preset.standard.
const laneWorkInsert = "    - id: tools.testkit-job\n      name: tools.testkit-job\n" +
	"    - id: workflow.engine\n      name: workflow.engine\n" +
	"    - id: workflow.tools\n      name: workflow.tools\n" +
	"- id: preset.standard\n  merge:\n    children:\n      tool.jobs: {}\n"

// laneJobTick is how often testkit_job writes a tick line (builtin.JobTick).
const laneJobTick = 500 * time.Millisecond

// laneToolUse is an assistant message calling tool name with args.
func laneToolUse(id, call, name string, args any) vocab.Message {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	m, err := vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.ToolUseBlock(call, name, raw))
	if err != nil {
		panic(err)
	}
	return m
}

// laneLongWorkflow is a `workflow` call whose script runs until it is stopped,
// in the interpreter of this operating system.
func laneLongWorkflow(id, call string) vocab.Message {
	script, interpreter := "sleep 600\n", "bash"
	if runtime.GOOS == "windows" {
		script, interpreter = "Start-Sleep -Seconds 600\n", "pwsh"
	}
	return laneToolUse(id, call, "workflow", map[string]any{
		"meta":        map[string]string{"name": "lane-long", "description": "runs until it is stopped"},
		"script":      script,
		"interpreter": interpreter,
	})
}

// laneKeep marks the open document, so a later check sees it was not replaced.
func (r *laneRun) keep(t *testing.T) {
	t.Helper()
	if _, err := scenario.Eval[bool](r.b, `window.laneKept = true`); err != nil {
		t.Fatalf("mark the page: %v", err)
	}
}

// kept fails t unless the document laneKeep marked is still the page's.
func (r *laneRun) kept(t *testing.T, what string) {
	t.Helper()
	if ok, err := scenario.Eval[bool](r.b, `window.laneKept === true`); err != nil || !ok {
		t.Fatalf("%s: the page was reloaded or replaced (%v)", what, err)
	}
}

// TestLaneStopsAJobAndAWorkflow is TC-33's browser half ("Cancel a job and a
// workflow in Chromium"): the model starts a background job, and the person
// stops it with its Stop in the session panel's Background jobs section; then
// the model runs a foreground workflow that would run for minutes, and the
// person stops it with the Stop on its node in the transcript. Both end
// cancelled in their views on the live stream, on the same document, with no
// reload; no tripwire fires.
func TestLaneStopsAJobAndAWorkflow(t *testing.T) {
	const started = "The job is running in the background."
	const noticed = "The background job was stopped."
	r := startLaneWith(t, laneWorkInsert,
		laneToolUse("m1", "call_lane_job", "testkit_job", map[string]any{}),
		laneText("m2", started),
		laneText("m3", noticed),
		laneLongWorkflow("m4", "call_lane_wf"))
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

	// The job: started by the model, stopped from its row.
	r.send(t, "Start the background job.")
	r.waitFor(t, "the model's answer after starting the job", shows(started)+` && `+idle)
	running := `#sp-jobs li.wj-row[data-status="running"]`
	r.waitFor(t, "the running job's row with its Stop", `!!document.querySelector('`+running+` form.wj-stop button')`)
	job, err := scenario.Eval[string](r.b, `document.querySelector('`+running+`').dataset.job`)
	if err != nil || job == "" {
		t.Fatalf("the running row names no job (%q, %v)", job, err)
	}
	q, _ := json.Marshal(job)
	row := `document.querySelector('#sp-jobs li.wj-row[data-job=' + JSON.stringify(` + string(q) + `) + ']')`
	r.keep(t)

	// Its output, opened: lines the job writes after the first fetch arrive
	// while the row is open, and nothing is asked while it is closed.
	summary := `#sp-jobs li.wj-row[data-job="` + job + `"] details.wj-output > summary`
	lastTick := `(() => { const m = [...((` + row + `?.querySelector('.wj-output-text')?.textContent) || '').matchAll(/tick (\d+)/g)]; return m.length ? +m[m.length-1][1] : 0; })()`
	if err := r.b.Click(summary); err != nil {
		t.Fatalf("open the job's output: %v", err)
	}
	r.waitFor(t, "the job's first output", lastTick+` > 0`)
	first, err := scenario.Eval[int](r.b, lastTick)
	if err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "output written after the first fetch", fmt.Sprintf(`%s >= %d`, lastTick, first+3))
	if err := r.b.Click(summary); err != nil {
		t.Fatalf("close the job's output: %v", err)
	}
	closed, err := scenario.Eval[int](r.b, lastTick)
	if err != nil {
		t.Fatal(err)
	}
	// Watch the closed output for six of the job's ticks: a tick past closed
	// within them is a closed output still following the job.
	window, cancel := context.WithTimeout(t.Context(), 6*laneJobTick)
	defer cancel()
	if scenario.Poll(window, func() bool {
		now, err := scenario.Eval[int](r.b, lastTick)
		return err == nil && now != closed
	}) == nil {
		t.Error("the closed output followed the job within six of its ticks")
	}
	if now, err := scenario.Eval[int](r.b, lastTick); err != nil || now != closed {
		t.Fatalf("the closed output still followed the job: tick %d, then %d (%v)", closed, now, err)
	}
	if err := r.b.Click(summary); err != nil {
		t.Fatalf("reopen the job's output: %v", err)
	}
	r.waitFor(t, "the reopened output following again", fmt.Sprintf(`%s > %d`, lastTick, closed+1))
	if err := r.b.Click(`#sp-jobs li.wj-row[data-job="` + job + `"] form.wj-stop button`); err != nil {
		t.Fatalf("stop the job: %v", err)
	}
	r.waitFor(t, "the job's row to end killed, by the user", `(() => { const n = `+row+`; return !!n && n.dataset.status === 'killed' && !n.querySelector('form.wj-stop') && (n.querySelector('.wj-reason')?.textContent || '').includes('cancelled by the user'); })()`)
	r.waitFor(t, "no job left running", `!document.querySelector('`+running+`')`)
	r.kept(t, "the job's stop")
	// The stopped job's end reaches the idle session as next-turn input, which
	// wakes a turn of its own; it is answered before the workflow is asked for,
	// so that turn cannot spend the workflow's reply.
	r.waitFor(t, "the job's end answered", shows(noticed)+` && `+idle)

	// The workflow: run by the model in the foreground, stopped from its node.
	r.send(t, "Run the long workflow.")
	node := `#transcript details.wr[data-node="workflow-run"]`
	r.waitFor(t, "the running workflow's node with its Stop", `!!document.querySelector('`+node+`[data-state="running"] form.wr-stop button')`)
	r.keep(t)
	if err := r.b.Click(node + `[data-state="running"] form.wr-stop button`); err != nil {
		t.Fatalf("stop the workflow: %v", err)
	}
	r.waitFor(t, "the workflow's node to end cancelled", `(() => { const n = document.querySelector('`+node+`'); return !!n && n.dataset.state === 'cancelled' && n.querySelector('.wr-state')?.dataset.state === 'cancelled' && !n.querySelector('form.wr-stop'); })()`)
	r.waitFor(t, "the cancelled turn to end", idle)
	r.kept(t, "the workflow's stop")
	if n, err := scenario.Eval[float64](r.b, `document.querySelectorAll('`+node+`').length`); err != nil || n != 1 {
		t.Errorf("workflow nodes: %v (%v), want one", n, err)
	}

	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// laneBackgroundWorkflow is a `workflow` call in the job form (DH-D-PTC-6)
// whose script narrates its tool endpoint and token, so the job's output shows
// them, and then runs until it is stopped.
func laneBackgroundWorkflow(id, call string) vocab.Message {
	script := "printf 'endpoint=%s\\n' \"$" + laneEnvEndpoint + "\" >&2\nprintf 'token=%s\\n' \"$" + laneEnvToken + "\" >&2\nsleep 600\n"
	interpreter := "bash"
	if runtime.GOOS == "windows" {
		script = "[Console]::Error.WriteLine(\"endpoint=$env:" + laneEnvEndpoint + "\")\n[Console]::Error.WriteLine(\"token=$env:" + laneEnvToken + "\")\nStart-Sleep -Seconds 600\n"
		interpreter = "pwsh"
	}
	return laneToolUse(id, call, "workflow", map[string]any{
		"meta":              map[string]string{"name": "lane-background", "description": "runs in the background until it is stopped"},
		"script":            script,
		"interpreter":       interpreter,
		"run_in_background": true,
	})
}

// The variables a workflow script reads its tool endpoint and token from
// (tools.EnvEndpoint, tools.EnvToken).
const (
	laneEnvEndpoint = "DSH_TOOL_ENDPOINT"
	laneEnvToken    = "DSH_TOOL_TOKEN"
)

var laneNarrated = regexp.MustCompile(`(?m)^(endpoint|token)=(\S+)\s*$`)

// TestLaneStopsABackgroundWorkflowFromTheJobsList is Stage 5.8's jobs-list
// check (DH-D-PTC-6, P-22): the model starts a background workflow, whose row
// in the session panel's Background jobs section shows its output; the person
// stops it with the row's Stop; the row ends killed on the live stream, and a
// later `dsh tool call` presenting the job's token to the still-running host is
// refused tools/token-rejected.
func TestLaneStopsABackgroundWorkflowFromTheJobsList(t *testing.T) {
	besideAnother(t)
	const started = "The workflow is running in the background."
	const noticed = "The background workflow was stopped."
	// The check is the jobs list and the token, not confinement: the script
	// runs unconfined, as pwsh cannot start under the Windows restricted token
	// (DH-E-SANDBOX-4, TestRestrictedTokenShellCannotStartDotNet).
	const unconfined = "- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n"
	r := startLaneEdits(t, laneWorkInsert, unconfined, nil, nil,
		laneBackgroundWorkflow("m1", "call_lane_bg_wf"),
		laneText("m2", started),
		laneText("m3", noticed))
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

	r.send(t, "Start the background workflow.")
	r.waitFor(t, "the model's answer after starting the workflow", shows(started)+` && `+idle)
	running := `#sp-jobs li.wj-row[data-status="running"]`
	r.waitFor(t, "the running workflow job's row with its Stop", `!!document.querySelector('`+running+` form.wj-stop button')`)
	job, err := scenario.Eval[string](r.b, `document.querySelector('`+running+`').dataset.job`)
	if err != nil || job == "" {
		t.Fatalf("the running row names no job (%q, %v)", job, err)
	}
	q, _ := json.Marshal(job)
	row := `document.querySelector('#sp-jobs li.wj-row[data-job=' + JSON.stringify(` + string(q) + `) + ']')`
	r.keep(t)
	if err := r.b.Click(`#sp-jobs li.wj-row[data-job="` + job + `"] details.wj-output > summary`); err != nil {
		t.Fatalf("open the job's output: %v", err)
	}
	r.waitFor(t, "the job's narrated endpoint and token", `/^token=\S+/m.test(`+row+`?.querySelector('.wj-output-text')?.textContent || '')`)
	shown, err := scenario.Eval[string](r.b, row+`.querySelector('.wj-output-text').textContent`)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]string{}
	for _, m := range laneNarrated.FindAllStringSubmatch(shown, -1) {
		kept[m[1]] = m[2]
	}
	if kept["endpoint"] == "" || kept["token"] == "" {
		t.Fatalf("job %s's output narrates no endpoint and token:\n%s", job, shown)
	}

	if err := r.b.Click(`#sp-jobs li.wj-row[data-job="` + job + `"] form.wj-stop button`); err != nil {
		t.Fatalf("stop the workflow job: %v", err)
	}
	r.waitFor(t, "the job's row to end killed, by the user", `(() => { const n = `+row+`; return !!n && n.dataset.status === 'killed' && !n.querySelector('form.wj-stop') && (n.querySelector('.wj-reason')?.textContent || '').includes('cancelled by the user'); })()`)
	r.waitFor(t, "no job left running", `!document.querySelector('`+running+`')`)
	r.kept(t, "the workflow job's stop")
	r.waitFor(t, "the job's end answered", shows(noticed)+` && `+idle)

	// The host still serves its endpoint; the stopped job's token is refused.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	late := exec.CommandContext(ctx, r.bin, "tool", "call", "read", "--arg", "file_path=late.txt")
	late.Env = append(os.Environ(), "DSH_HOME="+r.home, laneEnvEndpoint+"="+kept["endpoint"], laneEnvToken+"="+kept["token"])
	out, _ := late.CombinedOutput()
	if late.ProcessState == nil || late.ProcessState.ExitCode() == 0 || !strings.Contains(string(out), "tools/token-rejected") {
		t.Fatalf("a later call with job %s's token: exit %v\n%s", job, late.ProcessState, out)
	}
	t.Logf("job %s stopped from the jobs list; a later call with its token: %s", job, strings.TrimSpace(string(out)))

	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// TestLaneBoardKeepsTheDraft is the Shared tasks draft (DH-D-UIWORK-6 per-tab
// forms): while the owner types a task, the board changes elsewhere (a task
// written through the session's agent, not by this form) and the open
// section's poll redraws the cards; the subject typed so far, and its focus,
// survive on the same document.
func TestLaneBoardKeepsTheDraft(t *testing.T) {
	besideAnother(t)
	r := startLaneWith(t, "    - id: subagents\n      name: subagent.manager\n    - id: team.board\n      name: team.board\n")
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.waitFor(t, "the panel's keep-docked form", laneReady+`!!document.querySelector('#session-panel form.sp-dock')`)
	if code, err := scenario.Eval[int](r.b, `(async () => { const f = document.querySelector('#session-panel form.sp-dock'); return (await fetch(f.action, {method: 'POST', body: new URLSearchParams(new FormData(f)), credentials: 'same-origin', redirect: 'manual'})).status; })()`); err != nil || code >= 400 {
		t.Fatalf("keep docked: %d %v", code, err)
	}
	r.open(t)
	r.waitFor(t, "the board switched off", laneReady+`!!document.querySelector('section.work-board form.wb-mode button') && document.querySelector('section.work-board form.wb-create')?.hidden === true`)
	// The stream redraws the header, and the board with it, as it connects: one
	// expression finds, checks and presses the button, so no redraw parts them.
	// It presses once, a form that turns teamwork on and that htmx has bound.
	r.waitFor(t, "teamwork's turn-on button pressed", `(() => {
  const b = document.querySelector('section.work-board form.wb-mode button');
  if (!b?.form['htmx-internal-data'] || b.form.elements['on'].value !== 'true') return false;
  b.scrollIntoView({block: 'center'});
  const box = b.getBoundingClientRect();
  if (!(box.height > 0) || !b.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2))) return false;
  b.click();
  return true;
})()`)
	create := `document.querySelector('section.work-board form.wb-create')`
	r.waitFor(t, "the create form", `!!`+create+` && !`+create+`.hidden`)
	r.keep(t)
	const draft = "draft the owner is typing"
	if _, err := scenario.Eval[bool](r.b, `(() => { const i = `+create+`.querySelector('input[name=subject]'); i.focus(); i.value = "`+draft+`"; return true; })()`); err != nil {
		t.Fatalf("type the draft: %v", err)
	}
	if code, err := scenario.Eval[int](r.b, `(async () => { const f = `+create+`; const b = new URLSearchParams({_token: f.querySelector('input[name=_token]').value, subject: 'written elsewhere', description: ''}); return (await fetch(f.getAttribute('hx-post'), {method: 'POST', body: b, headers: {'HX-Request': 'true'}, credentials: 'same-origin'})).status; })()`); err != nil || code >= 400 {
		t.Fatalf("change the board elsewhere: %d %v", code, err)
	}
	r.waitFor(t, "the poll's redrawn cards", `[...document.querySelectorAll('section.work-board .wb-card .wb-subject')].some(s => s.textContent === 'written elsewhere')`)
	if ok, err := scenario.Eval[bool](r.b, `(() => { const i = `+create+`?.querySelector('input[name=subject]'); return !!i && i.value === "`+draft+`" && document.activeElement === i; })()`); err != nil || !ok {
		t.Fatalf("the background redraw lost the owner's draft (%v)", err)
	}
	// The reassignment draft: the owner chooses a new owner on one card (an
	// option added here, as this tree has no other member to offer) and keeps
	// focus on it while another task changes; the redraw keeps the very same
	// select, with its choice and its focus.
	pick := `document.querySelector('section.work-board .wb-card select[name=owner]')`
	r.waitFor(t, "a card's owner select", `!!`+pick)
	if _, err := scenario.Eval[bool](r.b, `(() => { const s = `+pick+`; s.add(new Option("chosen", "chosen")); s.value = "chosen"; s.dataset.draft = "kept"; s.focus(); return true; })()`); err != nil {
		t.Fatalf("choose an owner: %v", err)
	}
	if code, err := scenario.Eval[int](r.b, `(async () => { const f = `+create+`; const b = new URLSearchParams({_token: f.querySelector('input[name=_token]').value, subject: 'second change', description: ''}); return (await fetch(f.getAttribute('hx-post'), {method: 'POST', body: b, headers: {'HX-Request': 'true'}, credentials: 'same-origin'})).status; })()`); err != nil || code >= 400 {
		t.Fatalf("change the board again: %d %v", code, err)
	}
	r.waitFor(t, "the poll's redrawn cards", `[...document.querySelectorAll('section.work-board .wb-card .wb-subject')].some(s => s.textContent === 'second change')`)
	if ok, err := scenario.Eval[bool](r.b, `(() => { const s = document.querySelector('section.work-board .wb-card select[data-draft=kept]'); return !!s && s.value === "chosen" && document.activeElement === s && !!s.closest('form.wb-op'); })()`); err != nil || !ok {
		t.Fatalf("the background redraw lost the owner's reassignment choice (%v)", err)
	}
	r.kept(t, "the board's poll")
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
