//go:build scenario

package scenarios

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestChooseAFolderAndOpenItFromEitherMachine is DH-E-UISIDE-4 (Stage 11.2,
// step 58.3; M5-ENV-7): the folder chooser and "open in", in a browser at the
// host machine and in one on another machine.
//
// Given a fresh home and an editor of the catalogue. When, on each machine,
// the owner goes up to the roots, sees a hidden folder, creates a folder,
// picks it and types the path of a file, and then looks for "open in" in the
// session's row. Then the folder exists and is a workspace, the file's path is
// refused, the editor opens the folder and the page says so locally, and
// remotely nothing is drawn and the route answers "not found".
//
// The row's "filter by a prefix" is not driven: the chooser draws no filter
// (ui/dirpick), so the run records that part as unsupported.
//
// TEC-3 preflight: chromium, host-desktop-apps and second-machine-browser. An
// input the run lacks records "dropped (environment unavailable: <service>)",
// a failing check "fail (preflight: <service>)"; neither skips.
//
// Cleanup: DSH_SCENARIO_UISIDE4_CLEANUP (over {keep}) closes the editor and
// the SSH session; the created folders and the home are removed with the test.
//
// Inputs: DSH_BROWSER, DSH_SCENARIO_HOST2_BROWSER, DSH_SCENARIO_M5_SSH_HOST,
// DSH_SCENARIO_M5_APP_PROCESS, DSH_SCENARIO_UISIDE4_CLEANUP.
//
//dsh:scenario DH-E-UISIDE-4
func TestChooseAFolderAndOpenItFromEitherMachine(t *testing.T) {
	scenario.Run(t, "DH-E-UISIDE-4", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		m5Cleanup(t, "DSH_SCENARIO_UISIDE4_CLEANUP", "closes the opened editor and the SSH session; {keep} is true when the scenario failed")
		drive := m5Chromium(t)
		remote := m5SecondMachine(t)

		root := realDir(t, s.Workspace)
		if err := os.Mkdir(filepath.Join(root, ".hidden"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "a-file.txt"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		layer := chooserRoots(t, root)

		h, origin := m5Launch(t, s, drive, []string{"ANTHROPIC_API_KEY=" + openInCanary}, writeLayer(t, layer))
		_, editor := preflightDesktopApps(t, drive)
		dir := uiside4Choose(t, drive, origin, root, "picked-here")
		drive.newSession(t, origin, dir)
		drive.eval(t, `(document.querySelector('.nav-row .nav-menu').open = true)`, new(bool))
		button := `.nav-openin [data-app="` + editor + `"] button`
		drive.awaitTrue(t, time.Minute, "the editor in the session's row", `document.querySelector(`+jsString(button)+`)`)
		if err := drive.active(t).Click(button); err != nil {
			t.Fatal(err)
		}
		drive.awaitTrue(t, time.Minute, "the notice that the editor opened", `document.querySelector('.openin-opened')`)
		wantOpened(t, editor, dir)
		stopHost(t, h)

		origin = m5OverSSH(t, s, remote, writeLayer(t, s19NoOpen+layer))
		dir = uiside4Choose(t, remote, origin, root, "picked-away")
		remote.newSession(t, origin, dir)
		wantNoOpenIn(t, remote, editor)
	})
}

// uiside4Choose drives the chooser in c: the roots, root's hidden folder, a
// new folder name, picked, and the path of a file refused. It returns the
// picked folder.
func uiside4Choose(t *testing.T, c *chromium, origin, root, name string) string {
	t.Helper()
	top, _ := chooserLevel(t, c, origin, "")
	if _, ok := lists(top, root); !ok {
		t.Errorf("the roots level %+v lacks %s", top, root)
	}
	folders, _ := chooserLevel(t, c, origin, root)
	if f, ok := lists(folders, filepath.Join(root, ".hidden")); !ok || !f.Hidden {
		t.Errorf("the hidden folder is listed %v, flagged %v", ok, f.Hidden)
	}
	made := chooserCreate(t, c, origin, root, name)
	chooserPick(t, c, origin, made)

	var status int
	c.eval(t, `fetch(`+jsString(chooserURL(origin, filepath.Join(root, "a-file.txt")))+`).then((a) => a.status)`, &status)
	if status < http.StatusBadRequest || status >= http.StatusInternalServerError {
		t.Errorf("the path of a file answers %d, want a refusal", status)
	}
	return made
}
