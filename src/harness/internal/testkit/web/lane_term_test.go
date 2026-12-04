//go:build scenario

package web

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// laneTermFrame is the expression of the side panel's terminal frame document,
// once the island in it is mounted and attached.
const laneTermFrame = `(() => { const f = document.querySelector('#aside dsh-terminal > iframe:not([hidden])'); const d = f && f.contentDocument; return d && d.querySelector('dsh-terminal[data-state="connected"] .xterm-rows') ? d : null; })()`

// laneTermCount is the expression of how often the terminal's screen shows
// the lane's marker.
const laneTermCount = `((` + laneTermFrame + `)?.querySelector('.xterm-rows')?.textContent || '').split('lanemark').length - 1`

// TestLaneTerminalSurvivesReload is DH-D-UISIDE-7 in the browser: the side
// panel's "New terminal" opens a terminal of the session in a tab beside the
// conversation; the framed xterm island fits its pane and attaches; a command
// typed into it runs; after a reload the island reattaches and the snapshot
// restores the screen; closing the tab ends the terminal. No tripwire fires.
func TestLaneTerminalSurvivesReload(t *testing.T) {
	r := startLane(t)
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "?side=t1"); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the side panel's New terminal button", `!!document.querySelector('#aside form.side-new button')`)
	// A mouse click, as a person's: nothing (the header's toolbar) may cover it.
	if err := r.b.Click("#aside form.side-new button"); err != nil {
		t.Fatalf("new terminal: %v", err)
	}
	r.waitFor(t, "the attached terminal", `/[?&]side=t1\b/.test(location.search) && !!`+laneTermFrame)
	if fit, err := scenario.Eval[bool](r.b, `(() => { const el = (`+laneTermFrame+`).querySelector('dsh-terminal'); const p = el.fit.proposeDimensions(); return !!p && p.cols === el.term.cols && p.rows === el.term.rows; })()`); err != nil || !fit {
		t.Errorf("the terminal does not fit its pane (%v)", err)
	}
	// xterm's own input path (onData, then the socket), as a key typed into it:
	// CDP's synthetic key events reach xterm twice (keydown text and keypress).
	if _, err := scenario.Eval[bool](r.b, `((`+laneTermFrame+`).querySelector('dsh-terminal').term.input('echo lanemark\r', true), true)`); err != nil {
		t.Fatalf("type into the terminal: %v", err)
	}
	// The command line and its output: the shell ran it.
	r.waitFor(t, "the command's output", laneTermCount+` >= 2`)

	if err := r.b.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	r.waitFor(t, "the terminal reattached with its screen", `!!`+laneTermFrame+` && `+laneTermCount+` >= 2`)

	if err := r.b.Click(`#aside .side-tab[data-tab="t1"] .side-close`); err != nil {
		t.Fatalf("close the tab: %v", err)
	}
	r.waitFor(t, "the panel without the tab", `!document.querySelector('#aside .side-tab') && !document.querySelector('#aside dsh-terminal')`)
	if _, err := scenario.Eval[bool](r.b, `(window.laneTerms = undefined, fetch('/api/terminals/`+laneSession+`', {credentials: 'same-origin'}).then((x) => x.text()).then((s) => { window.laneTerms = s; }, (e) => { window.laneTerms = 'failed: ' + e; }), true)`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the terminal roster", `window.laneTerms !== undefined`)
	n, err := scenario.Eval[string](r.b, `window.laneTerms`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(n, `"id"`) || strings.HasPrefix(n, "failed") {
		t.Errorf("closing the tab left the terminal running: %s", n)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
