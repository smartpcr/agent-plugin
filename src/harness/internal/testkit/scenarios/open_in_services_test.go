//go:build scenario

package scenarios

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

// m5SecondMachine is the driver of the browser on the second machine, attached.
// The rest of its health check needs a running host: m5OverSSH does it.
func m5SecondMachine(t *testing.T, s *scenario.S) *chromium {
	t.Helper()
	addr := m5Input(t, svcSecondMachine, "DSH_SCENARIO_HOST2_BROWSER", "the DevTools address (ws:// or http://host:port) of the Chromium on the second machine")
	m5Preflight(t, svcSecondMachine, onAnotherMachine("DSH_SCENARIO_HOST2_BROWSER", addr))
	c := m5Closes(s, chromiumOn(t, addr))
	m5Preflight(t, svcSecondMachine, c.attach())
	return c
}

// secondMachineSees checks that c's active tab, not signed in, gets the host's sign-in page
// (401 auth/unauthorized) at link's origin, and that link then signs it in. No
// error holds the link, which carries a launch token.
func secondMachineSees(c *chromium, link string) error {
	origin := originOf(link)
	st, text, err := c.loaded(origin)
	switch {
	case err != nil:
		return fmt.Errorf("the second machine's browser at %s: %w", origin, err)
	case st != http.StatusUnauthorized || !strings.Contains(text, "auth/unauthorized"):
		return fmt.Errorf("the second machine's browser at %s: status %d, want the sign-in page (401 auth/unauthorized)", origin, st)
	}
	if st, _, err = c.loaded(link); err != nil || st != http.StatusOK {
		return fmt.Errorf("the second machine's browser opening the launch link at %s: status %d, loaded %v", origin, st, err == nil)
	}
	return nil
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
	m5StopFirst(t, s, h)
	var link string
	if !pollUntil(2*time.Minute, 200*time.Millisecond, func() bool {
		link = launchLink.FindString(plainText(h.Stdout.String()))
		return link != ""
	}) {
		m5Preflight(t, svcSecondMachine, errors.New("the host started over SSH printed no launch link within 2m"))
	}
	m5Preflight(t, svcSecondMachine, secondMachineSees(remote, link))
	t.Logf("preflight %s: %s showed the sign-in page and signed in", svcSecondMachine, originOf(link))
	return originOf(link)
}

// newSessionIn starts a session in dir, already a workspace of the host, from
// the signed-in page at origin and opens it. newSession adds the workspace
// itself, which the host refuses for a registered folder.
func (c *chromium) newSessionIn(t *testing.T, origin, dir string) {
	t.Helper()
	// A refusal's page, which may be the one shown, holds no form token.
	if err := c.active(t).Navigate(origin + "/"); err != nil {
		t.Fatal(err)
	}
	id := c.workspaceIn(t, dir)
	var made struct{ Session, Problem string }
	c.eval(t, fmt.Sprintf(`fetch('/sessions', {method: 'POST', body: 'workspace=' + encodeURIComponent(%s) + '&requestId=open-in-' + Date.now(),
		headers: {'X-DSH-Token': %s, 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json'}})
		.then((r) => r.json()).then((s) => ({Session: s.session || '', Problem: JSON.stringify(s)}))`, jsString(id), chromiumToken), &made)
	if made.Session == "" {
		t.Fatalf("no session started in workspace %s (%s): %s", id, dir, made.Problem)
	}
	c.openSession(t, origin, made.Session)
}

// workspaceIn is the id of the host's workspace at dir.
func (c *chromium) workspaceIn(t *testing.T, dir string) string {
	t.Helper()
	var listed []storageWorkspaceView
	c.eval(t, `fetch('/workspaces', {headers: {Accept: 'application/json'}}).then((r) => r.json())`, &listed)
	i := slices.IndexFunc(listed, func(w storageWorkspaceView) bool { return sameDir(w.Path, dir) })
	if i < 0 {
		t.Fatalf("%s is not among the host's workspaces %+v", dir, listed)
	}
	return listed[i].ID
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

// chooserCreate makes the folder name in parent with the chooser's form. The
// folder must not exist before, or finding it after would prove nothing.
func chooserCreate(t *testing.T, c *chromium, origin, parent, name string) string {
	t.Helper()
	made := filepath.Join(parent, name)
	if _, err := os.Lstat(made); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s before the chooser creates it: %v, want it absent", made, err)
	}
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
	// The pick leads home, which a host with no model answers with /setup, a page
	// without the sidebar: the host's own list says what was registered.
	c.awaitTrue(t, time.Minute, "the page after picking "+dir,
		`['/', '/setup'].includes(location.pathname) && document.readyState === 'complete'`)
	c.workspaceIn(t, dir)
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
	files, editor, err := desktopApps(c)
	m5Preflight(t, svcDesktopApps, err)
	t.Logf("preflight %s: file manager %s, editor %s", svcDesktopApps, files, editor)
	return files, editor
}

// desktopApps asks the host for its catalogue; an answer that is not one, or
// that lacks a file manager or an editor, is the error.
func desktopApps(c *chromium) (files, editor string, err error) {
	var apps []desktopApp
	if err := c.tryEval(`fetch('/open-in', {credentials: 'same-origin'}).then((a) => {
		if (!a.ok) throw new Error('GET /open-in answers ' + a.status);
		return a.json();
	})`, &apps); err != nil {
		return "", "", fmt.Errorf("reading the catalogue: %w", err)
	}
	for _, a := range apps {
		switch {
		case a.Kind == "file-manager" && files == "":
			files = a.ID
		case a.Kind == "editor" && editor == "":
			editor = a.ID
		}
	}
	if files == "" || editor == "" {
		return "", "", fmt.Errorf("the catalogue holds %+v: want a file manager and an editor", apps)
	}
	return files, editor, nil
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
