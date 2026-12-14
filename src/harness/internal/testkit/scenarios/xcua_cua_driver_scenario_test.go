//go:build scenario

package scenarios

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
// application is offered an application approval first; then a click, typed
// text, a chord and a scroll are delivered in the background and the typed
// text shows in the window's next snapshot; a ref of an earlier snapshot and a
// ref the seam never listed are refused as computer/stale-reference before they
// reach the driver.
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
	i := slices.IndexFunc(apps, func(a scenario.ComputerApp) bool { return a.Identity == appID })
	if i < 0 {
		t.Fatalf("%s is not running: %+v", appID, apps)
	}
	app := apps[i]
	ws, err := c.Windows(ctx, session, app.ID)
	if err != nil || len(ws) == 0 {
		t.Fatalf("%s has no window: %v", appID, err)
	}
	win := ws[0]
	_, refs, err := c.Snapshot(ctx, session, app.ID, win)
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
	// The click, the text, the chord and a scroll, each recorded by the
	// application: the text shows in its next snapshot.
	text := fmt.Sprintf("dsh-xcua-1-%d", time.Now().UnixNano())
	steps := []struct {
		what string
		do   func() (string, error)
	}{
		{"click", func() (string, error) { return c.Click(ctx, session, app.ID, win, refs[0]) }},
		{"type", func() (string, error) { return c.Type(ctx, session, app.ID, win, "", text) }},
		{"chord", func() (string, error) { return c.Key(ctx, session, app.ID, win, "cmd+a") }},
		{"scroll", func() (string, error) { return c.Scroll(ctx, session, app.ID, win, refs[0], 3) }},
	}
	for _, s := range steps {
		if code, err := s.do(); err != nil {
			t.Fatalf("%s in %s: %s %v", s.what, appID, code, err)
		}
	}
	tree, fresh, err := c.Snapshot(ctx, session, app.ID, win)
	if err != nil || !strings.Contains(tree, text) {
		t.Fatalf("%s did not record the typed text %q: %v\n%s", appID, text, err, tree)
	}
	if other, owin := windowed(t, c, session, apps, appID); owin != "" {
		verdict, kind, name := c.ClickPolicy(ctx, session, other.ID, owin)
		if verdict != "ask" || kind != "application" || !strings.Contains(name, other.Identity) {
			t.Fatalf("a click in %s, not granted, is not offered an approval: %s %s %s", other.Identity, verdict, kind, name)
		}
	}
	if !slices.Contains(fresh, refs[0]) {
		if code, _ := c.Click(ctx, session, app.ID, win, refs[0]); code != "computer/stale-reference" {
			t.Fatalf("a ref of an earlier snapshot: %q, want computer/stale-reference", code)
		}
	}
	if code, _ := c.Click(ctx, session, app.ID, win, "never-listed"); code != "computer/stale-reference" {
		t.Fatalf("a ref the seam never listed: %q, want computer/stale-reference", code)
	}
}
