//go:build scenario

package web

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneOpenInAndCreatePlugin is the session panel's hand-offs (C183,
// DH-D-UISIDE-9) in the browser, for the owner at the machine: "Open in" lists
// what GET /open-in answers, an operator application among them, in the panel,
// in the sidebar row's actions and in the file browser's header, and "Create
// your plugin" lands on a new session with the creator preset and a first
// draft. The web profile declares only the standard preset, so the lane inserts
// the shipped creator beside it. It opens no application: that is DH-E-HOST-10's.
func TestLaneOpenInAndCreatePlugin(t *testing.T) {
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" {
		// The host offers "open in" only with a display; nothing is drawn on it.
		t.Setenv("DISPLAY", ":0")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	edits := "- id: host.openpath\n  merge:\n    apps:\n      - id: lane-app\n        label: Lane App\n        kind: editor\n        command: ['" + filepath.ToSlash(exe) + "']\n"
	r := startLaneEdits(t, laneCreatorInsert(t), edits, nil, nil, laneText("m1", "Ready."))
	r.open(t)
	// Wide enough for the sidebar to be drawn beside the session.
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	// A turn makes the session resident, with the folder the items open.
	r.send(t, "Are you ready?")
	r.waitFor(t, "the answer", shows("Ready.")+` && `+idle)
	added, err := scenario.Eval[int](r.b, `fetch('/workspaces', {method: 'POST', credentials: 'same-origin', body: new URLSearchParams({`+
		`_token: document.querySelector('input[name="_token"]').value, path: `+strconv.Quote(r.work)+`})}).then((a) => a.status)`)
	if err != nil || added >= 400 {
		t.Fatalf("add the workspace %s: %d, %v", r.work, added, err)
	}
	r.open(t)
	if err := r.b.Click("#session-panel-toggle"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the operator's application in the panel", `document.querySelector('#session-panel [data-app="lane-app"] button').getBoundingClientRect().height > 0`)
	drawn, err := scenario.Eval[string](r.b, `[...document.querySelectorAll('#session-panel .openin-apps [data-app]')].map((e) => e.dataset.app).join()`)
	if err != nil {
		t.Fatal(err)
	}
	served, err := scenario.Eval[string](r.b, `fetch('/open-in', {credentials: 'same-origin'}).then((a) => a.json()).then((l) => l.map((a) => a.id).join())`)
	if err != nil || drawn != served {
		t.Errorf("the panel lists %q, the catalogue %q (%v)", drawn, served, err)
	}

	if _, err := scenario.Eval[bool](r.b, `document.querySelector('.nav-row .nav-menu').open = true`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the application in the sidebar row's actions", `document.querySelector('.nav-openin [data-app="lane-app"] button').getBoundingClientRect().height > 0`)

	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/files"); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Click(".fb-openin summary"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the application in the file browser's header", `document.querySelector('#fb-openin [data-app="lane-app"] button').getBoundingClientRect().height > 0`)

	r.open(t)
	if err := r.b.Click("#session-panel-toggle"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "\"Create your plugin\" in the panel", `document.querySelector('#session-panel form[data-route="plugins.create"] button').getBoundingClientRect().height > 0`)
	if err := r.b.Click(`#session-panel form[data-route="plugins.create"] button`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the new session with its draft", `location.pathname.startsWith('/sessions/') && !location.pathname.endsWith('/`+laneSession+`') && document.querySelector('#composer-text').value.startsWith('Create a plugin that')`)
	r.waitFor(t, "the creator preset on the new session", `document.querySelector('[data-preset="creator"]') !== null || [...document.querySelectorAll('option[value="creator"]')].some((e) => e.selected)`)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// laneCreatorInsert is an entry declaring the shipped creator preset
// (agentpreset/presets/creator.yml).
func laneCreatorInsert(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash("../../boot/agentpreset/presets/creator.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return "    - id: preset.creator\n      name: agent.preset\n      config:\n" +
		regexp.MustCompile(`(?m)^(.)`).ReplaceAllString(strings.ReplaceAll(string(b), "\r\n", "\n"), "        $1")
}
