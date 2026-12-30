//go:build scenario

package web

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the replay recording's assistant messages the lane and its workflow members answer with
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// LaneRunSessionEnv names a file TestLaneConnectionsAndRunNode exports its
// session to: how internal/ui/work/run/testdata/background_session.dshx, the
// run node golden's recorded session, was recorded.
const LaneRunSessionEnv = "DSH_LANE_RUN_SESSION"

// laneMemberWorkflow is a background `workflow` call whose script starts two
// members through `dsh tool call workflow_agent` and then runs until stopped.
func laneMemberWorkflow(id, call, bin string) vocab.Message {
	member := "'" + bin + "' tool call workflow_agent --arg prompt=check-%[1]s --arg label=%[1]s\n"
	interpreter, sleep := "bash", "sleep 600\n"
	if runtime.GOOS == "windows" {
		member, interpreter, sleep = "& "+member, "pwsh", "Start-Sleep -Seconds 600\n"
	}
	return laneToolUse(id, call, "workflow", map[string]any{
		"meta":              map[string]string{"name": "lane-members", "description": "checks two parts in the background"},
		"script":            fmt.Sprintf(member, "api") + fmt.Sprintf(member, "ui") + sleep,
		"interpreter":       interpreter,
		"run_in_background": true,
	})
}

// TestLaneConnectionsAndRunNode is M5-TC-22's browser half: on the connections
// page of the built dsh web the owner links the account of a stub OAuth MCP
// server through the server's authorization page and unlinks it, and each
// phase is drawn on the same document, where a provider choice answered
// meanwhile keeps the authorization link; then the model starts a background
// workflow, whose run node shows its job id, links its members to their
// sessions, and stops the job and not the turn.
func TestLaneConnectionsAndRunNode(t *testing.T) {
	besideAnother(t)
	server, issuer := scenario.StartOAuthMCP(t, "dsh")
	edits := fmt.Sprintf(`- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
- id: sandbox.local
  merge:
    probeTimeout: 60000000000
    launchTimeout: 60000000000
- id: sharing
  merge:
    kinds:
      mcp:
        enabled: true
        endpoint: 127.0.0.1
- id: mcp.fleet
  merge:
    servers:
      tickets:
        url: %q
        oauth:
          issuer: %q
          clientId: dsh
    connectors:
      helpdesk:
        url: https://helpdesk.invalid/mcp
`, server, issuer)
	// sandbox.local gets a minute per start, as laneSandboxProbe explains: on a
	// loaded host the script's stage can pass the 5 s launch default.
	const started, noticed = "The members run in the background.", "The background workflow was stopped."
	r := startLaneEdits(t, laneWorkInsert+"- insert:\n    - id: web.service\n      name: web.service\n    - id: subagents\n      name: subagent.manager\n    - id: workflow.agent\n      name: workflow.agent\n", edits, nil,
		[][]vocab.Message{{laneText("c1", "api is fine")}, {laneText("c2", "ui is fine")}},
		laneMemberWorkflow("m1", "call_lane_members", scenario.BinTagged(t, "testhook")),
		laneText("m2", started), laneText("m3", noticed))
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}

	// The account: every phase below reaches the page on its live stream.
	if err := r.b.Navigate(r.proxy.URL() + "/settings?section=connections"); err != nil {
		t.Fatal(err)
	}
	phase := func(p string) string {
		return `document.getElementById('account-tickets')?.dataset.phase === '` + p + `' && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
	}
	// The stream can redraw a button between a pointer's aim and its press.
	click := func(id string) {
		t.Helper()
		if ok, err := scenario.Eval[bool](r.b, `(() => { const b = document.getElementById('`+id+`'); b?.click(); return !!b; })()`); err != nil || !ok {
			t.Fatalf("no %s to click: %v", id, err)
		}
	}
	r.waitFor(t, "the unlinked account", `document.getElementById('ui-state')?.dataset.state === 'live' && !!window.htmx && `+phase("unlinked"))
	// The hosted connector is the host's own; tickets is a server and no
	// connector. No permit reaches helpdesk's origin.
	r.waitFor(t, "the hosted connector's row", `document.getElementById('connector-helpdesk')?.dataset.kind === 'hosted' && !document.getElementById('connector-tickets')`)
	r.keep(t)
	// A row the page does not have arrives on the stream with the slot its
	// buttons answer into: the row is taken off the page, and a link started
	// apart from it changes the account.
	if code, err := scenario.Eval[int](r.b, `(async () => { const f = document.getElementById('account-tickets-form'), body = new URLSearchParams(new FormData(f)), to = document.getElementById('account-tickets-link').getAttribute('hx-post'); `+
		`document.getElementById('mcp-tickets').remove(); return (await fetch(to, {method: 'POST', body, credentials: 'same-origin'})).status; })()`); err != nil || code != 200 {
		t.Fatalf("start a link apart from the page: %d %v", code, err)
	}
	r.waitFor(t, "the row back with an empty answer slot", phase("linking")+` && document.getElementById('account-tickets-answer')?.childElementCount === 0`)
	click("account-tickets-link")
	r.waitFor(t, "the account being linked, with its authorization link", phase("linking")+` && !!document.getElementById('account-tickets-authorize')`)
	// The answer to a provider choice leaves the link where it is. Here it is a
	// refusal, because the lane's layer inserts items the profile already has;
	// the page draws it as it draws a saved choice
	// (ui/settings TestProviderChoiceKeepsAPendingLink).
	click("web-search-save")
	r.waitFor(t, "the provider choice answered, the authorization link kept", `document.getElementById('connections-web')?.dataset.outcome === 'failed' && `+phase("linking")+` && !!document.getElementById('account-tickets-authorize')`)
	auth, err := scenario.Eval[string](r.b, `document.getElementById('account-tickets-authorize').href`)
	if err != nil {
		t.Fatal(err)
	}
	// The link opens a tab of its own, so the settings page stays open.
	tab, err := r.b.NewTab()
	if err != nil {
		t.Fatal(err)
	}
	if err := tab.Navigate(auth); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	r.waitFor(t, "the linked account, its used-up link gone", phase("linked")+` && !document.getElementById('account-tickets-authorize')`)
	r.waitFor(t, "the linked server connected", `document.getElementById('mcp-tickets')?.dataset.state === 'connected'`)
	click("account-tickets-unlink")
	r.waitFor(t, "the unlinked account", phase("unlinked"))
	r.kept(t, "linking and unlinking")

	// The run node, with the session panel docked so its jobs list is drawn too.
	r.open(t)
	r.waitFor(t, "the panel's keep-docked form", laneReady+`!!document.querySelector('#session-panel form.sp-dock')`)
	if code, err := scenario.Eval[int](r.b, `(async () => { const f = document.querySelector('#session-panel form.sp-dock'); return (await fetch(f.action, {method: 'POST', body: new URLSearchParams(new FormData(f)), credentials: 'same-origin', redirect: 'manual'})).status; })()`); err != nil || code >= 400 {
		t.Fatalf("keep docked: %d %v", code, err)
	}
	r.open(t)
	r.waitFor(t, "the docked panel", laneReady+`document.getElementById('session-panel')?.hasAttribute('data-docked')`)
	r.send(t, "Check both parts in the background.")
	r.waitFor(t, "the model's answer after starting the workflow", shows(started)+` && `+idle)
	node := `document.querySelector('#transcript details.wr[data-node="workflow-run"]')`
	r.waitFor(t, "the running node with both members ended", node+`?.dataset.state === 'running' && `+node+`.querySelectorAll('.wr-member[data-outcome="completed"] a[href^="/sessions/"]').length === 2`)
	job, err := scenario.Eval[string](r.b, `(() => { const j = `+node+`.querySelector('.wr-job'); return j && j.offsetParent && j.textContent.includes(j.dataset.job) ? j.dataset.job : ''; })()`)
	if err != nil || job == "" {
		t.Fatalf("the run node shows no job id (%q, %v)", job, err)
	}
	if file := os.Getenv(LaneRunSessionEnv); file != "" {
		cmd := exec.CommandContext(t.Context(), r.bin, "--home", r.home, "session", "export", laneSession, "--out", filepath.Clean(file))
		cmd.Env = append(os.Environ(), "DSH_HOME="+r.home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("export the session: %v\n%s", err, out)
		}
	}
	// The jobs list is drawn by another renderer from the jobs service: its one
	// running row names the job the node must name.
	running := `#sp-jobs li.wj-row[data-status="running"]`
	r.waitFor(t, "the running job's row in the jobs list", `document.querySelectorAll('`+running+`').length === 1`)
	if listed, err := scenario.Eval[string](r.b, `document.querySelector('`+running+`').dataset.job`); err != nil || listed != job {
		t.Fatalf("the run node shows job %q; the jobs list runs %q (%v)", job, listed, err)
	}
	r.keep(t)
	if err := r.b.Click(`#transcript details.wr[data-node="workflow-run"] form.wr-stop button`); err != nil {
		t.Fatalf("stop the run from its node: %v", err)
	}
	r.waitFor(t, "the run ended with no Stop left", `!['running', 'stopping'].includes(`+node+`?.dataset.state ?? 'running') && !`+node+`.querySelector('form.wr-stop')`)
	r.waitFor(t, "the job's end answered", shows(noticed)+` && `+idle)
	r.kept(t, "the run's stop")
	t.Logf("job %s shown and stopped from its run node", job)

	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
