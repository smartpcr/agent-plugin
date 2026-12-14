//go:build scenario

package scenarios

import (
	"fmt"
	"runtime"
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
// Given service:computer-use-desktop with the Cua Driver, dsh's x.computer.mcp
// starts it under the default confinement (the sandbox policy dsh resolves for
// the driver, as in DH-E-MEDIA-5) and lists the probe application; a
// computer_screenshot of the probe's window through that dsh session, allowed
// once, leaves the session's only image attachment, the window's: no
// whole-screen image exists in the session's attachments
// (media5WindowImagesOnly). When the adapter starts it, then the handshake (the preflight) names the Cua Driver, its tools
// pass the recipe check and its permission tool reports every operating-system
// permission granted, without prompting; a driver version other than the tested
// one is a logged warning, never a failure. Through the computer seam, with the
// application DSH_CUA_APP pre-granted: its window is snapshot into element refs
// and captured as an image no larger than the recipe asks; a click on a
// snapshot ref is delivered without an approval; a click in any other
// application is offered an application approval first. A click on a ref, a
// click at a point, typed text, a chord and a scroll each way are delivered in
// the background, and the probe application records each one (its window's
// next snapshot shows it), while the user's pointer and foreground window do
// not change (cuaDesktopState before and after). A ref of an earlier snapshot is refused by the
// seam, and its token by the driver itself, each as computer/stale-reference,
// as is a ref the seam never listed. A cancelled click says the outcome is
// unknown and to observe before retrying. Once the probe quits (cmd+q), a
// click in its window is computer/stale-reference.
// Cleanup: the slot is released, the driver stopped and its process tree's end
// confirmed, even when the scenario fails; a failure logs the adapter's and
// the driver entry's status.
//
// A driver that does not start or whose handshake or recipe check fails records
// `fail (preflight: computer-use-desktop)`, which D-M5-5 may record as `dropped
// (environment unavailable: computer-use-desktop)`.
//
// Inputs: DSH_CUA_DRIVER, the Cua Driver's command line (cua-driver mcp);
// DSH_CUA_DRIVER_OS, the operating systems it runs on (darwin by default);
// DSH_CUA_APP, the bundle identifier of the running probe application: one
// window whose accessibility text shows a line per input it receives ("clicked
// <element>", "clicked at <x>,<y>", "typed <text>", "key <chord>", "scrolled
// down", "scrolled up"), whose first element a click may safely press, and
// that quits on cmd+q, and that is not the foreground application;
// DSH_CUA_DESKTOP_STATE, on a desktop other than macOS, a shell command
// printing the pointer position and the foreground window; DSH_CUA_SCREEN_SIZE,
// on a desktop other than macOS, the screen's size as <width>x<height> (the
// probe's window must not have its proportions); and the
// DSH_SCENARIO_MEDIA5_* layer inputs of DH-E-MEDIA-5 for the confined start.
//
//dsh:scenario DH-E-XCUA-1
func TestCuaDriverRecipe(t *testing.T) {
	cuaPlatform(t)
	appID := m5Input(t, svcDesktop, "DSH_CUA_APP", "the bundle identifier of the running probe application that records its inputs")
	// The driver starts under the default confinement as x.computer.mcp
	// launches it in dsh; the in-process seam below is the recipe fixture.
	d, listing := startCuaConfined(t, cuaDshInputs(t))
	dapp := media5ListedID(listing, "("+appID+")")
	if dapp == "" {
		t.Fatalf("the confined driver's listing lacks %s:\n%s", appID, listing)
	}
	// Through dsh, the probe's window is captured into the session: its only
	// image attachment, and the window's, not the whole screen's.
	media5Screenshot(t, d, dapp, media5Windows(t, d, dapp))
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

	// Each input is recorded by the probe, and the record shows in the
	// window's next snapshot.
	recorded := func(what, want string) {
		t.Helper()
		tree, _, err := c.Snapshot(ctx, session, app.ID, win)
		if err != nil || !strings.Contains(tree, want) {
			t.Fatalf("%s: %s did not record %q: %v\n%s", what, appID, want, err, tree)
		}
	}
	deliver := func(what string, code string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s in %s: %s %v", what, appID, code, err)
		}
	}
	// Background delivery: the user's pointer and foreground window are
	// observed before the inputs and must be the same after them.
	desktop := cuaDesktopState(t)
	text := fmt.Sprintf("dsh-xcua-1-%d", time.Now().UnixNano())
	code, err := c.Click(ctx, session, app.ID, win, refs[0])
	deliver("a click on a ref", code, err)
	recorded("a click on a ref", "clicked ")
	code, err = c.ClickAt(ctx, session, app.ID, win, w/2, h/2)
	deliver("a click at a point", code, err)
	recorded("a click at a point", "clicked at ")
	code, err = c.Type(ctx, session, app.ID, win, "", text)
	deliver("typed text", code, err)
	recorded("typed text", "typed "+text)
	code, err = c.Key(ctx, session, app.ID, win, "cmd+a")
	deliver("a chord", code, err)
	recorded("a chord", "key cmd+a")
	code, err = c.Scroll(ctx, session, app.ID, win, "", 3)
	deliver("a scroll down", code, err)
	recorded("a scroll down", "scrolled down")
	code, err = c.Scroll(ctx, session, app.ID, win, "", -3)
	deliver("a scroll up", code, err)
	recorded("a scroll up", "scrolled up")
	if now := cuaDesktopState(t); now != desktop {
		t.Fatalf("the inputs moved the user's pointer or foreground window:\nbefore %s\nafter  %s", desktop, now)
	}

	if other, owin := windowed(t, c, session, apps, appID); owin != "" {
		verdict, kind, name := c.ClickPolicy(ctx, session, other.ID, owin)
		if verdict != "ask" || kind != "application" || !strings.Contains(name, other.Identity) {
			t.Fatalf("a click in %s, not granted, is not offered an approval: %s %s %s", other.Identity, verdict, kind, name)
		}
	}
	// refs are from the first snapshot: the seam refuses them, and the driver
	// itself refuses their tokens, each as computer/stale-reference.
	if code, _ := c.Click(ctx, session, app.ID, win, refs[0]); code != "computer/stale-reference" {
		t.Fatalf("a ref of an earlier snapshot: %q, want computer/stale-reference", code)
	}
	if code, err := c.DriverClick(ctx, app.ID, win, refs[0]); code != "computer/stale-reference" {
		t.Fatalf("the driver on a token of an earlier snapshot: %q %v, want computer/stale-reference", code, err)
	}
	if code, _ := c.Click(ctx, session, app.ID, win, "never-listed"); code != "computer/stale-reference" {
		t.Fatalf("a ref the seam never listed: %q, want computer/stale-reference", code)
	}
	// A click cancelled once the driver has it returns within the bound,
	// saying the input may have been delivered and to observe first.
	took, err := c.ClickAtCancelledInFlight(ctx, session, app.ID, win, w/2, h/2, cuaCancelBound)
	if err == nil || !strings.Contains(err.Error(), "observe before retrying") {
		t.Fatalf("a click cancelled in flight: %v, want the outcome unknown and to observe first", err)
	}
	if took > cuaCancelBound {
		t.Fatalf("a click cancelled in flight returned %s after the cancel, want within %s", took, cuaCancelBound)
	}
	// The probe quits on cmd+q; its window is then gone.
	code, err = c.Key(ctx, session, app.ID, win, "cmd+q")
	deliver("quitting the probe", code, err)
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, err := c.ClickAt(ctx, session, app.ID, win, w/2, h/2)
		if code == "computer/stale-reference" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a click in the closed window of %s: %q %v, want computer/stale-reference", appID, code, err)
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	// The cleanup (cuaStart) stops the driver and confirms its process tree
	// ended; it fails the test when a driver process remains.
}

// cuaDesktopMac prints the foreground application's bundle identifier and
// front window, then the pointer position, on macOS.
const cuaDesktopMac = `osascript -e 'tell application "System Events"' -e 'set p to first application process whose frontmost is true' -e 'set w to ""' -e 'try' -e 'set w to name of front window of p' -e 'end try' -e 'return (bundle identifier of p) & " | " & w' -e 'end tell' && osascript -l JavaScript -e 'ObjC.import("AppKit"); var p = $.NSEvent.mouseLocation; Math.round(p.x) + "," + Math.round(p.y)'`

// cuaDesktopState is the user's foreground window and pointer position as the
// desktop reports them, read outside the driver: on macOS through osascript,
// elsewhere through DSH_CUA_DESKTOP_STATE.
func cuaDesktopState(t *testing.T) string {
	t.Helper()
	cmd := cuaDesktopMac
	if runtime.GOOS != "darwin" {
		cmd = m5Input(t, svcDesktop, "DSH_CUA_DESKTOP_STATE", "a shell command printing the pointer position and the foreground window")
	}
	out, err := shell(t, cmd)
	if err != nil || strings.TrimSpace(out) == "" {
		t.Fatalf("observing the pointer and foreground window (%s): %v\n%s", cmd, err, out)
	}
	return strings.TrimSpace(out)
}
