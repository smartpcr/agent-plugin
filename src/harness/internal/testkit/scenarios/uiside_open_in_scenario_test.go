//go:build scenario

package scenarios

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
// (ui/dirpick). Until it does, a run that gets through everything else fails
// with the row "incomplete (unsupported: chooser prefix filter)".
//
// TEC-3 preflight: chromium, host-desktop-apps and second-machine-browser. An
// input the run lacks records "dropped (environment unavailable: <service>)",
// a failing check "fail (preflight: <service>)"; neither skips.
//
// Cleanup: DSH_SCENARIO_UISIDE4_CLEANUP (over {keep}) closes the editor and
// the SSH session; the created folders and the home are removed with the test.
//
// Inputs: DSH_BROWSER, DSH_SCENARIO_HOST2_BROWSER, DSH_SCENARIO_M5_SSH_HOST,
// DSH_SCENARIO_M5_APP_PROCESS, DSH_SCENARIO_M5_CLOSE_APPS,
// DSH_SCENARIO_UISIDE4_CLEANUP.
//
//dsh:scenario DH-E-UISIDE-4
func TestChooseAFolderAndOpenItFromEitherMachine(t *testing.T) {
	scenario.Run(t, "DH-E-UISIDE-4", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_UISIDE4_CLEANUP", "closes the opened editor and the SSH session; {keep} is true when the scenario failed")
		drive := m5Chromium(t, s)
		remote := m5SecondMachine(t, s)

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
		drive.newSessionIn(t, origin, dir)
		drive.eval(t, `(document.querySelector('.nav-row .nav-menu').open = true)`, new(bool))
		button := `.nav-openin [data-app="` + editor + `"] button`
		drive.awaitTrue(t, time.Minute, "the editor in the session's row", `document.querySelector(`+jsString(button)+`)`)
		if err := drive.active(t).Click(button); err != nil {
			t.Fatal(err)
		}
		drive.awaitTrue(t, time.Minute, "the notice that the editor opened", `document.querySelector('.openin-opened')`)
		wantOpened(t, editor, dir)
		stopHost(t, h)
		m5CloseApps(t) // an editor open in the workspace keeps it from being removed

		origin = m5OverSSH(t, s, remote, writeLayer(t, s19NoOpen+layer))
		dir = uiside4Choose(t, remote, origin, root, "picked-away")
		remote.newSessionIn(t, origin, dir)
		wantNoOpenIn(t, remote, editor)

		const incomplete = "incomplete (unsupported: chooser prefix filter): every other step of DH-E-UISIDE-4 was driven"
		scenario.Cause(t, incomplete)
		t.Error(incomplete)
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

	file := filepath.Join(root, "a-file.txt")
	b := c.active(t)
	if err := b.Navigate(chooserURL(origin, root)); err != nil {
		t.Fatal(err)
	}
	// The field holds the level's path.
	c.eval(t, `(document.querySelector('#dirpick-path').value = '', true)`, new(bool))
	if err := b.SendKeys("#dirpick-path", file); err != nil {
		t.Fatal(err)
	}
	if err := b.Click("#dirpick-go"); err != nil {
		t.Fatal(err)
	}
	c.awaitTrue(t, time.Minute, "the answer to the typed path",
		`new URLSearchParams(location.search).get('path') === `+jsString(file)+` && document.readyState === 'complete'`)
	var got struct {
		Status int
		Text   string
	}
	c.eval(t, `({Status: performance.getEntriesByType('navigation')[0].responseStatus, Text: document.body.innerText})`, &got)
	if got.Status != http.StatusNotFound || !strings.Contains(got.Text, noSuchFolder) {
		t.Errorf("typing the path of a file answers %d %q, want 404 %q", got.Status, got.Text, noSuchFolder)
	}
	return made
}

// noSuchFolder is the chooser's refusal of a path that is no directory
// (dirbrowse/not-found, workspaces.refused.directory-not-found in English).
const noSuchFolder = "the folder does not exist"
