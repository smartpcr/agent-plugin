//go:build scenario

package scenarios

import (
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestOpenAWorkspaceInAnApplicationOnlyAtTheMachine is DH-E-HOST-10 (Stage
// 11.2, step 58.18; M5-ENV-7): "open in" opens a workspace in an application
// at the machine, and does not exist away from it.
//
// Given a registered workspace on a machine with a file manager and an editor
// of the catalogue. When the owner uses "open in" for each in a local browser,
// and then looks for it in the second machine's browser on a host started over
// SSH. Then each application runs on the workspace directory and holds no
// harness credential; away from the machine no control is drawn, the routes
// answer 404 and no application starts.
//
// TEC-3 preflight: host-desktop-apps (the host's catalogue finds a file
// manager and an editor) and second-machine-browser (its browser loads the
// host's sign-in page); chromium drives both. An input the run lacks records
// "dropped (environment unavailable: <service>)", a failing check "fail
// (preflight: <service>)"; neither skips.
//
// Cleanup: DSH_SCENARIO_HOST10_CLEANUP (over {keep}) closes the opened
// applications and the SSH session, and keeps the host's process list when the
// scenario failed; the home is removed with the test.
//
// Inputs: DSH_BROWSER, DSH_SCENARIO_HOST2_BROWSER, DSH_SCENARIO_M5_SSH_HOST,
// DSH_SCENARIO_M5_APP_PROCESS, DSH_SCENARIO_M5_CLOSE_APPS,
// DSH_SCENARIO_HOST10_CLEANUP. On macOS the
// operator has moved the editor out of /Applications into an indexed folder.
//
//dsh:scenario DH-E-HOST-10
func TestOpenAWorkspaceInAnApplicationOnlyAtTheMachine(t *testing.T) {
	scenario.Run(t, "DH-E-HOST-10", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_HOST10_CLEANUP", "closes the opened applications and the SSH session; {keep} is true when the process list is kept")
		drive := m5Chromium(t, s)
		remote := m5SecondMachine(t, s)

		dir := realDir(t, s.Workspace)
		h, origin := m5Launch(t, s, drive, []string{"ANTHROPIC_API_KEY=" + openInCanary})
		files, editor := preflightDesktopApps(t, drive)
		drive.newSession(t, origin, dir)
		if err := drive.active(t).Click("#session-panel-toggle"); err != nil {
			t.Fatal(err)
		}
		for _, app := range []string{files, editor} {
			if err := drive.active(t).Click(`#session-panel [data-app="` + app + `"] button`); err != nil {
				t.Fatalf("opening the workspace in %s: %v", app, err)
			}
			drive.awaitTrue(t, time.Minute, "the notice that "+app+" opened", `document.querySelector('#session-panel .openin-opened')`)
			wantOpened(t, app, dir)
			drive.eval(t, `(document.querySelector('#session-panel .openin-opened').remove(), true)`, new(bool))
		}
		stopHost(t, h)
		m5CloseApps(t)

		origin = m5OverSSH(t, s, remote, writeLayer(t, s19NoOpen))
		remote.newSessionIn(t, origin, dir)
		wantNoOpenIn(t, remote, editor)
		for _, app := range []string{files, editor} {
			if p := appProcess(t, app, dir); p.Started {
				t.Errorf("%s started on the host for a browser on another machine", app)
			}
		}
	})
}

// m5CloseApps closes the applications opened so far, so one seen later was
// started later.
func m5CloseApps(t *testing.T) {
	t.Helper()
	if out, err := shell(t, need(t, "DSH_SCENARIO_M5_CLOSE_APPS", "a command closing the applications the scenario opened")); err != nil {
		t.Fatalf("closing the opened applications: %v\n%s", err, out)
	}
}
