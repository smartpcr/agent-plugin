//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The TEC-3 services of the workspace hand-off scenarios (DH-E-HOST-5,
// DH-E-HOST-10, DH-E-UISIDE-4), as their rows name them.
const (
	svcSecondMachine = "second-machine-browser"
	svcDesktopApps   = "host-desktop-apps"
)

// openInCanary is a credential in the host's environment; no application the
// host starts may hold it.
const openInCanary = "dsh-canary-open-in"

// m5SecondMachine is the driver of the browser on the second machine. Its
// health check needs a running host: m5OverSSH does it.
func m5SecondMachine(t *testing.T) *chromium {
	t.Helper()
	addr := m5Input(t, svcSecondMachine, "DSH_SCENARIO_HOST2_BROWSER", "the DevTools address (ws:// or http://host:port) of the Chromium on the second machine")
	notThisMachine(t, addr)
	return chromiumOn(t, addr)
}

// m5OverSSH starts the host over SSH from the second machine with a forwarded
// port, checks that the second machine's browser loads its page (the
// service:second-machine-browser preflight), signs that browser in and returns
// the origin.
func m5OverSSH(t *testing.T, s *scenario.S, remote *chromium, layer string) string {
	t.Helper()
	line := m5Input(t, svcSecondMachine, "DSH_SCENARIO_M5_SSH_HOST",
		"a command over {bin}, {home} and {layer} that, from the second machine, runs `{bin} --home {home} --layer {layer} web` on this one through ssh -tt with the port forwarded, and prints its output")
	h := startShellTree(t, expand(line, map[string]string{"bin": s.Bin, "home": s.Home, "layer": layer}))
	var link string
	waitUntil(t, 2*time.Minute, "launch link from the host started over SSH", func() bool {
		link = launchLink.FindString(plainText(h.Stdout.String()))
		return link != ""
	})
	var err error
	if st := remote.step(t, "second machine", "open", originOf(link)); st.Status == 0 || st.Status >= http.StatusInternalServerError {
		err = fmt.Errorf("the second machine's browser at %s: status %d", st.URL, st.Status)
	}
	m5Preflight(t, svcSecondMachine, err)
	t.Logf("preflight %s: %s loaded the sign-in page", svcSecondMachine, originOf(link))
	return remote.signIn(t, link)
}

// chooserRoots is a layer that lets the chooser browse dirs.
func chooserRoots(t *testing.T, dirs ...string) string {
	t.Helper()
	b, err := json.Marshal(dirs)
	if err != nil {
		t.Fatal(err)
	}
	return "- id: dirbrowse.local\n  name: dirbrowse.local\n  merge:\n    roots: " + string(b) + "\n"
}

// chosen is one folder the chooser lists.
type chosen struct {
	Path   string
	Hidden bool
}

// chooserURL is the chooser at path, the roots level when it is empty.
func chooserURL(origin, path string) string {
	if path == "" {
		return origin + "/directories/choose"
	}
	return origin + "/directories/choose?path=" + url.QueryEscape(path)
}

// chooserLevel reads every window of the chooser at path. windows is how many
// there were: more than one when the first said the level is incomplete.
func chooserLevel(t *testing.T, c *chromium, origin, path string) (folders []chosen, windows int) {
	t.Helper()
	for at := chooserURL(origin, path); at != ""; windows++ {
		if err := c.active(t).Navigate(at); err != nil {
			t.Fatalf("opening the chooser at %q: %v", path, err)
		}
		var page struct {
			Folders []chosen
			More    string
		}
		// Below the roots the first entry is the parent.
		c.eval(t, fmt.Sprintf(`({Folders: [...document.querySelectorAll('#dirpick-list a.dirpick-entry')].slice(%d)
			.map((a) => ({Path: a.dataset.path, Hidden: a.dataset.hidden === 'true'})),
			More: (document.querySelector('.dirpick-more a') || {href: ''}).href})`, min(len(path), 1)), &page)
		folders, at = append(folders, page.Folders...), page.More
	}
	return folders, windows
}

// lists reports the folder at path among folders.
func lists(folders []chosen, path string) (chosen, bool) {
	for _, f := range folders {
		if samePath(f.Path, path) {
			return f, true
		}
	}
	return chosen{}, false
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// realDir is dir with its links resolved, as the chooser names it.
func realDir(t *testing.T, dir string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// chooserCreate makes the folder name in parent with the chooser's form.
func chooserCreate(t *testing.T, c *chromium, origin, parent, name string) string {
	t.Helper()
	b := c.active(t)
	if err := b.Navigate(chooserURL(origin, parent)); err != nil {
		t.Fatal(err)
	}
	if err := b.SendKeys("#dirpick-name", name); err != nil {
		t.Fatal(err)
	}
	if err := b.Click("#dirpick-create"); err != nil {
		t.Fatal(err)
	}
	made := filepath.Join(parent, name)
	waitUntil(t, time.Minute, "folder "+made+" on the host", func() bool {
		info, err := os.Stat(made)
		return err == nil && info.IsDir()
	})
	return made
}

// chooserPick registers dir as a workspace with the chooser's button.
func chooserPick(t *testing.T, c *chromium, origin, dir string) {
	t.Helper()
	b := c.active(t)
	if err := b.Navigate(chooserURL(origin, dir)); err != nil {
		t.Fatal(err)
	}
	if err := b.Click("#dirpick-add-button"); err != nil {
		t.Fatal(err)
	}
	c.awaitTrue(t, time.Minute, "the page after picking "+dir, `location.pathname === '/'`)
	c.awaitTrue(t, time.Minute, "the workspace "+dir+" in the sidebar",
		`document.getElementById('nav-list').textContent.includes(`+jsString(filepath.Base(dir))+`)`)
}

// desktopApp is one application GET /open-in answers.
type desktopApp struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// preflightDesktopApps is service:host-desktop-apps' preflight: the host's
// catalogue finds a file manager and an editor. It returns their ids.
func preflightDesktopApps(t *testing.T, c *chromium) (files, editor string) {
	t.Helper()
	var apps []desktopApp
	c.eval(t, `fetch('/open-in', {credentials: 'same-origin'}).then((a) => a.ok ? a.json() : [])`, &apps)
	for _, a := range apps {
		switch {
		case a.Kind == "file-manager" && files == "":
			files = a.ID
		case a.Kind == "editor" && editor == "":
			editor = a.ID
		}
	}
	var err error
	if files == "" || editor == "" {
		err = fmt.Errorf("the catalogue holds %+v: want a file manager and an editor", apps)
	}
	m5Preflight(t, svcDesktopApps, err)
	t.Logf("preflight %s: file manager %s, editor %s", svcDesktopApps, files, editor)
	return files, editor
}

// startedApp is what the operator's process listing says of an application.
type startedApp struct {
	Started bool     `json:"started"`
	Dir     string   `json:"dir"` // the directory it opened
	Env     []string `json:"env"` // its environment, NAME=value
}

// appProcess asks the operator's command for the application app started since
// the scenario began.
func appProcess(t *testing.T, app, dir string) startedApp {
	t.Helper()
	var p startedApp
	operatorJSON(t, "DSH_SCENARIO_M5_APP_PROCESS",
		`lists the process of the application {app} started on the host for {dir} and writes {"started","dir","env"} to {out}`,
		map[string]string{"app": app, "dir": dir}, &p)
	return p
}

// wantOpened checks that app runs on dir and holds no harness credential.
func wantOpened(t *testing.T, app, dir string) {
	t.Helper()
	p := appProcess(t, app, dir)
	if !p.Started || !samePath(filepath.Clean(p.Dir), dir) {
		t.Errorf("%s: started %v on %q, want %q", app, p.Started, p.Dir, dir)
	}
	if len(p.Env) == 0 {
		t.Errorf("%s: the listing gives no environment, so it proves nothing about credentials", app)
	}
	for _, kv := range p.Env {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(name), "DSH_") || strings.Contains(kv, openInCanary) {
			t.Errorf("%s holds the harness's %s", app, name)
		}
	}
}

// wantNoOpenIn checks that the page of a host reached from another machine
// draws no "open in", and that its routes answer "not found".
func wantNoOpenIn(t *testing.T, c *chromium, app string) {
	t.Helper()
	var drawn int
	c.eval(t, `document.querySelectorAll('.openin-apps, .nav-openin, .fb-openin, [data-route="workspace.open-in"]').length`, &drawn)
	if drawn != 0 {
		t.Errorf("%d \"open in\" controls are drawn away from the machine", drawn)
	}
	var status []int
	c.eval(t, `(async () => {
		const h = {'X-DSH-Token': `+chromiumToken+`};
		return [(await fetch('/open-in')).status, (await fetch('/workspaces/any/open-in/`+app+`', {method: 'POST', headers: h})).status];
	})()`, &status)
	for i, st := range status {
		if st != http.StatusNotFound {
			t.Errorf("\"open in\" route %d answers %d away from the machine, want 404", i, st)
		}
	}
}
