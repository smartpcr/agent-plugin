//go:build scenario

package scenarios

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// svcDesktop is service:computer-use-desktop: a logged-in desktop session with
// the operator's computer-use MCP server installed and its operating-system
// permissions granted by hand.
const svcDesktop = "computer-use-desktop"

// cuaStart reads the desktop's inputs, records a driver that only runs on another
// operating system as `not run (macos-return-stage)`, then runs the TEC-3
// preflight: the driver starts as x.computer.mcp starts it and the adapter's
// start check passes (handshake, every recipe tool and argument, permissions
// reported granted without prompting). A failure records `fail (preflight:
// computer-use-desktop)` naming what is missing (D-M5-5 may record the row
// `dropped (environment unavailable: computer-use-desktop)` from this record).
// The cleanup releases the slot, which stops the driver, and fails the scenario
// when the stop is not confirmed.
func cuaStart(t *testing.T, preGranted ...string) *scenario.ComputerUse {
	t.Helper()
	command := m5Input(t, svcDesktop, "DSH_CUA_DRIVER", "the computer-use MCP server's command line (the Cua Driver: cua-driver mcp)")
	platforms := "darwin"
	if v := strings.TrimSpace(os.Getenv("DSH_CUA_DRIVER_OS")); v != "" {
		platforms = v
	}
	if !slices.Contains(strings.Split(platforms, ","), runtime.GOOS) {
		m5End(t, "not run (macos-return-stage)", fmt.Sprintf("the driver %q runs on %s, not on this %s desktop", command, platforms, runtime.GOOS))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	c, err := scenario.StartComputerUse(ctx, strings.Fields(command), preGranted)
	m5Preflight(t, svcDesktop, err)
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	st := c.Status()
	t.Logf("preflight %s: %s %s (%s); warnings %v", svcDesktop, st.Provider, st.Version, st.Reason, st.Warnings)
	return c
}

// TestComputerUseMCPOnDesktop: a real external computer-use MCP server on a
// logged-in desktop (x-cua-browser-voice.md DH-E-MEDIA-5; DH-D-XCUA-1, C203).
// Authored in Stage 6.4 for 58.10; executed only in Stage 11.4.
//
// Given service:computer-use-desktop (the driver installed, its permissions
// granted by hand, a desktop with a running application that has a window),
// when the adapter starts the driver as x.computer.mcp does, then the driver
// lists every tool and argument of the recipe (the preflight); through the
// computer seam the running applications are listed with their windows; a click
// in an application that is not pre-granted is offered an application approval
// naming the driver and the application before anything reaches the driver; the
// first session's access holds the desktop lease, and a second session's access
// is computer/busy. Cleanup: the slot is released, the driver stopped and its
// stop confirmed, even when the scenario fails.
//
// Inputs: DSH_CUA_DRIVER, the driver's command line; DSH_CUA_DRIVER_OS, the
// operating systems the driver runs on (comma separated, darwin by default).
//
//dsh:scenario DH-E-MEDIA-5
func TestComputerUseMCPOnDesktop(t *testing.T) {
	c := cuaStart(t)
	ctx := t.Context()
	if miss := c.RecipeMissing(); miss != "" {
		t.Fatalf("the started driver lacks a recipe tool: %s", miss)
	}
	if st := c.Status(); !st.Available || st.Provider != "cua-driver" || st.Version == "" {
		t.Fatalf("the seam does not report the started driver: %+v", st)
	}
	apps, err := c.Apps(ctx, "media5-a")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(apps, func(a scenario.ComputerApp) bool { return len(a.Windows) > 0 })
	if i < 0 {
		t.Fatalf("no running application has a window: %+v", apps)
	}
	app := apps[i]
	verdict, kind, name := c.ClickPolicy(ctx, "media5-a", app.ID, app.Windows[0])
	if verdict != "ask" || kind != "application" || !strings.Contains(name, "cua-driver") || !strings.Contains(name, app.Identity) {
		t.Fatalf("a click in %s without a grant is not offered an application approval: %s %s %s", app.Identity, verdict, kind, name)
	}
	if st := c.Status(); !strings.HasPrefix(st.LeaseHolder, "media5-a") {
		t.Fatalf("the first session does not hold the desktop lease: %+v", st)
	}
	if got := c.Acquire(ctx, "media5-b"); got != "computer/busy" {
		t.Fatalf("a second session's access to the leased desktop: %q, want computer/busy", got)
	}
}
