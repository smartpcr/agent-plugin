//go:build scenario

package scenarios

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestCuaDriverRecipe: the recipe against a real Cua Driver on a logged-in
// desktop (x-cua-browser-voice.md DH-E-XCUA-1; DH-D-XCUA-1, C203). Authored in
// Stage 6.4 for 58.10; executed only in Stage 11.4.
//
// Given service:computer-use-desktop with the Cua Driver, when the adapter
// starts it, then the handshake (the preflight) names the Cua Driver, its tools
// pass the recipe check and its permission tool reports every operating-system
// permission granted, without prompting; a driver version other than the tested
// one is a logged warning, never a failure. Through the computer seam, with the
// application DSH_CUA_APP pre-granted: its window is snapshot into element refs
// and captured as an image no larger than the recipe asks; a click on a
// snapshot ref is delivered without an approval; a click in any other
// application is offered an application approval first; a ref the seam never
// listed is refused as computer/stale-reference before it reaches the driver.
// Cleanup: the slot is released, the driver stopped and its stop confirmed,
// even when the scenario fails.
//
// A driver that does not start or whose handshake or recipe check fails records
// `fail (preflight: computer-use-desktop)`, which D-M5-5 may record as `dropped
// (environment unavailable: computer-use-desktop)`.
//
// Inputs: DSH_CUA_DRIVER, the Cua Driver's command line (cua-driver mcp);
// DSH_CUA_DRIVER_OS, the operating systems it runs on (darwin by default);
// DSH_CUA_APP, the bundle identifier of a running application with an open
// window whose first element a click may safely press (a scratch TextEdit).
//
//dsh:scenario DH-E-XCUA-1
func TestCuaDriverRecipe(t *testing.T) {
	appID := m5Input(t, svcDesktop, "DSH_CUA_APP", "the bundle identifier of a running application with an open window to click in")
	c := cuaStart(t, appID)
	ctx := t.Context()
	st := c.Status()
	if !st.Available || st.Provider != "cua-driver" || st.Version == "" || !strings.HasPrefix(st.Reason, "permissions granted") {
		t.Fatalf("the handshake is not a Cua Driver with its permissions granted: %+v", st)
	}
	for _, w := range st.Warnings {
		t.Logf("warning: %s", w)
	}
	const session = "xcua1"
	apps, err := c.Apps(ctx, session)
	if err != nil {
		t.Fatal(err)
	}
	var app, other scenario.ComputerApp
	for _, a := range apps {
		switch {
		case a.Identity == appID:
			app = a
		case other.ID == "" && len(a.Windows) > 0:
			other = a
		}
	}
	if app.ID == "" || len(app.Windows) == 0 {
		t.Fatalf("%s is not running with a window: %+v", appID, apps)
	}
	win := app.Windows[0]
	refs, err := c.Snapshot(ctx, session, app.ID, win)
	if err != nil || len(refs) == 0 {
		t.Fatalf("the snapshot of %s has no element ref: %v", appID, err)
	}
	w, h, n, err := c.Screenshot(ctx, session, app.ID, win)
	if err != nil || n == 0 || w <= 0 || h <= 0 || max(w, h) > scenario.ComputerMaxImage {
		t.Fatalf("the screenshot of %s: %d bytes %dx%d, %v", appID, n, w, h, err)
	}
	if verdict, _, _ := c.ClickPolicy(ctx, session, app.ID, win); verdict != "allow" {
		t.Fatalf("a click in the pre-granted %s: %s", appID, verdict)
	}
	if code, err := c.Click(ctx, session, app.ID, win, refs[0]); err != nil {
		t.Fatalf("a click on the snapshot ref %s: %s %v", refs[0], code, err)
	}
	if other.ID != "" {
		verdict, kind, name := c.ClickPolicy(ctx, session, other.ID, other.Windows[0])
		if verdict != "ask" || kind != "application" || !strings.Contains(name, other.Identity) {
			t.Fatalf("a click in %s, not granted, is not offered an approval: %s %s %s", other.Identity, verdict, kind, name)
		}
	}
	if code, _ := c.Click(ctx, session, app.ID, win, "never-listed"); code != "computer/stale-reference" {
		t.Fatalf("a ref the seam never listed: %q, want computer/stale-reference", code)
	}
}
