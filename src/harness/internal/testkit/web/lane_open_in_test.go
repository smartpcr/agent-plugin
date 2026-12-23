//go:build scenario

package web

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneOpenInAndCreatePlugin is the session panel's hand-offs (C183,
// DH-D-UISIDE-9) in the browser, for the owner at the machine: "Open in" lists
// what GET /open-in answers, an operator application among them, and "Create
// your plugin" lands on a new session with the creator preset and a first
// draft. It opens no application: that is DH-E-HOST-10's.
func TestLaneOpenInAndCreatePlugin(t *testing.T) {
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" {
		// The host offers "open in" only with a display; nothing is drawn on it.
		t.Setenv("DISPLAY", ":0")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	edits := "- id: host.openpath\n  merge:\n    config:\n      apps:\n        - id: lane-app\n          label: Lane App\n          kind: editor\n          command: ['" + filepath.ToSlash(exe) + "']\n"
	r := startLaneEdits(t, "", edits, func(t *testing.T, root, wd string) {
		st, err := sqlite.OpenHome(t.Context(), home.New(root), sqlite.WithKind("lane-seed"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(t.Context())
		reg, err := workspace.Open(t.Context(), st)
		if err == nil {
			_, err = reg.Add(t.Context(), wd)
		}
		if err != nil {
			t.Fatal(err)
		}
	}, nil)
	r.open(t)
	if err := r.b.Click("#session-panel-toggle"); err != nil {
		t.Fatal(err)
	}
	const apps = `[...document.querySelectorAll('#session-panel .openin-apps [data-app]')].map((e) => e.dataset.app).join()`
	r.waitFor(t, "the operator's application in the panel", `document.querySelector('#session-panel [data-app="lane-app"] button').getBoundingClientRect().height > 0`)
	drawn, err := scenario.Eval[string](r.b, apps)
	if err != nil {
		t.Fatal(err)
	}
	served, err := scenario.Eval[string](r.b, `(async () => (await (await fetch('/open-in', {credentials: 'same-origin'})).json()).map((a) => a.id).join())()`)
	if err != nil || drawn != served {
		t.Errorf("the panel lists %q, the catalogue %q (%v)", drawn, served, err)
	}
	if err := r.b.Click(`#session-panel form[data-route="plugins.create"] button`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the new session with its draft", `location.pathname.startsWith('/sessions/') && !location.pathname.endsWith('/`+laneSession+`') && document.querySelector('#composer-text').value.startsWith('Create a plugin that')`)
	r.waitFor(t, "the creator preset on the new session", `[...document.querySelectorAll('#session-panel [value="creator"]')].some((e) => e.checked || e.selected)`)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
