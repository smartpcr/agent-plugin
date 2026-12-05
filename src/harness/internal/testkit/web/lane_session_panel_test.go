//go:build scenario

package web

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneSessionPanelDocksAndCloses is the session panel (DH-E-UISIDE-1 step
// 9, ui-sidebar-workspace.md §6.2 "Session panel") in the browser: with "keep
// docked" on, a wide page draws the panel beside the transcript without
// opening it, the transcript making room; a narrow page draws no panel until
// the toggle opens it as an overlay above the page, Escape closes it and
// focus is back on the toggle. No tripwire fires.
func TestLaneSessionPanelDocksAndCloses(t *testing.T) {
	r := startLane(t)
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.waitFor(t, "the panel's keep-docked form", laneReady+`!!document.querySelector('#session-panel form.sp-dock')`)
	if code, err := scenario.Eval[int](r.b, `(async () => { const f = document.querySelector('#session-panel form.sp-dock'); return (await fetch(f.action, {method: 'POST', body: new URLSearchParams(new FormData(f)), credentials: 'same-origin', redirect: 'manual'})).status; })()`); err != nil || code >= 400 {
		t.Fatalf("keep docked: %d %v", code, err)
	}
	r.open(t)
	r.waitFor(t, "the docked panel's mark", laneReady+`document.getElementById('session-panel')?.hasAttribute('data-docked')`)

	const panel = `document.getElementById('session-panel')`
	docked := `(() => { const p = ` + panel + `, m = document.querySelector('#main > *'); if (!p || !m || p.matches(':popover-open')) return false; const b = p.getBoundingClientRect(), c = m.getBoundingClientRect(); return getComputedStyle(p).display !== 'none' && b.width >= 300 && b.left >= c.right - 1; })()`
	r.waitFor(t, "the docked panel beside the transcript", docked)

	// Narrow: no room for the dock; the panel is a popover the toggle opens.
	if err := r.b.Viewport(700, 900); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the undrawn panel at narrow width", `getComputedStyle(`+panel+`).display === 'none'`)
	if err := r.b.Click("#session-panel-toggle"); err != nil {
		t.Fatalf("toggle: %v", err)
	}
	r.waitFor(t, "the overlay", panel+`.matches(':popover-open') && `+panel+`.getBoundingClientRect().width > 0`)
	if err := r.b.Press(browser.KeyEscape); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "Escape closing the overlay", `!`+panel+`.matches(':popover-open') && getComputedStyle(`+panel+`).display === 'none'`)
	if id, err := scenario.Eval[string](r.b, `document.activeElement?.id || ''`); err != nil || id != "session-panel-toggle" {
		t.Errorf("focus after Escape is on %q (%v), want the toggle", id, err)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}
