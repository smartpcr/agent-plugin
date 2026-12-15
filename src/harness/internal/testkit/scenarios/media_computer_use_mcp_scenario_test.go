//go:build scenario

package scenarios

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
	command := cuaPlatform(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	c, err := scenario.StartComputerUse(ctx, strings.Fields(command), preGranted)
	m5Preflight(t, svcDesktop, err)
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	// Registered after the Close above, so it runs first: on failure the
	// driver's output and the process list are kept before the teardown.
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("driver diagnostics: %s", c.Diagnostics())
			t.Logf("process list:\n%s", cuaProcesses(t))
		}
	})
	st := c.Status()
	t.Logf("preflight %s: %s %s (%s); warnings %v", svcDesktop, st.Provider, st.Version, st.Reason, st.Warnings)
	return c
}

// cuaPlatform reads the driver's command line and records a driver that only
// runs on another operating system as `not run (macos-return-stage)`, before
// any other input is read or anything is started.
func cuaPlatform(t *testing.T) string {
	t.Helper()
	command := m5Input(t, svcDesktop, "DSH_CUA_DRIVER", "the computer-use MCP server's command line (the Cua Driver: cua-driver mcp)")
	platforms := "darwin"
	if v := strings.TrimSpace(os.Getenv("DSH_CUA_DRIVER_OS")); v != "" {
		platforms = v
	}
	if !slices.Contains(strings.Split(platforms, ","), runtime.GOOS) {
		m5End(t, "not run (macos-return-stage)", fmt.Sprintf("the driver %q runs on %s, not on this %s desktop", command, platforms, runtime.GOOS))
	}
	return command
}

// cuaCancelBound bounds how long a computer call cancelled in flight may take
// to return.
const cuaCancelBound = 5 * time.Second

// cuaProcesses is the platform's process list, for a failure report.
func cuaProcesses(t *testing.T) string {
	cmd := "ps -axo pid,ppid,command"
	if runtime.GOOS == "windows" {
		cmd = "tasklist /V"
	}
	out, err := shell(t, cmd)
	if err != nil {
		return fmt.Sprintf("%s: %v\n%s", cmd, err, out)
	}
	return out
}

// windowed is the first listed application whose windows the seam lists (the
// guard refuses a terminal's) and that has one, with its first window.
func windowed(t *testing.T, c *scenario.ComputerUse, session string, apps []scenario.ComputerApp, skip string) (scenario.ComputerApp, string) {
	t.Helper()
	for _, a := range apps {
		if a.Identity == skip {
			continue
		}
		if ws, err := c.Windows(t.Context(), session, a.ID); err == nil && len(ws) > 0 {
			return a, ws[0]
		}
	}
	return scenario.ComputerApp{}, ""
}

// TestComputerUseMCPOnDesktop: a real external computer-use MCP server on a
// logged-in desktop (x-cua-browser-voice.md DH-E-MEDIA-5; DH-D-XCUA-1, C203).
// Authored in Stage 6.4 for 58.10; executed only in Stage 11.4.
//
// Given service:computer-use-desktop (the driver installed, its permissions
// granted by hand, a desktop with a running application that has a window),
// when the adapter starts the driver over stdio as x.computer.mcp does, then
// the driver lists every tool and argument of the recipe (the preflight); a
// wrong driver path is computer/unavailable and starts nothing; through the
// computer seam the running applications are listed and a window of one that
// is not pre-granted is found; a click there is offered an application
// approval naming the driver and the application before anything reaches the
// driver; the first session's access holds the desktop lease, a second
// session's access is computer/busy and gets it once the first's turn ends.
// Then the same steps run through the dsh binary, which starts the
// driver under its own sandbox policy and answers every call through the tool
// pipeline and the owner answerer, a second dsh process's computer call is
// computer/busy during the first's turn and delivered once it ends, and a
// session grant from the web client is used and revoked (media5ThroughDsh,
// media5Grants). Cleanup:
// the slot is released, the driver stopped and its stop confirmed, even when
// the scenario fails.
//
// Inputs: DSH_CUA_DRIVER, the driver's command line; DSH_CUA_DRIVER_OS, the
// operating systems the driver runs on (comma separated, darwin by default);
// and media5ThroughDsh's.
//
//dsh:scenario DH-E-MEDIA-5
func TestComputerUseMCPOnDesktop(t *testing.T) {
	cuaPlatform(t)
	c := cuaStart(t)
	ctx := t.Context()
	if miss := c.RecipeMissing(); miss != "" {
		t.Fatalf("the started driver lacks a recipe tool: %s", miss)
	}
	if st := c.Status(); !st.Available || st.Provider != "cua-driver" || st.Version == "" {
		t.Fatalf("the seam does not report the started driver: %+v", st)
	}
	wrong := []string{filepath.Join(t.TempDir(), "no-such-cua-driver"), "mcp"}
	if _, err := scenario.StartComputerUse(ctx, wrong, nil); scenario.ReasonOf(err) != "computer/unavailable" {
		t.Fatalf("a wrong driver path: %v, want computer/unavailable", err)
	}
	apps, err := c.Apps(ctx, "media5-a")
	if err != nil {
		t.Fatal(err)
	}
	app, win := windowed(t, c, "media5-a", apps, "")
	if win == "" {
		t.Fatalf("no running application has a window the seam lists: %+v", apps)
	}
	verdict, kind, name := c.ClickPolicy(ctx, "media5-a", app.ID, win)
	if verdict != "ask" || kind != "application" || !strings.Contains(name, "cua-driver") || !strings.Contains(name, app.Identity) {
		t.Fatalf("a click in %s without a grant is not offered an application approval: %s %s %s", app.Identity, verdict, kind, name)
	}
	if st := c.Status(); !strings.HasPrefix(st.LeaseHolder, "media5-a") {
		t.Fatalf("the first session does not hold the desktop lease: %+v", st)
	}
	if got := c.Acquire(ctx, "media5-b"); got != "computer/busy" {
		t.Fatalf("a second session's access to the leased desktop: %q, want computer/busy", got)
	}
	c.EndTurn("media5-a")
	if got := c.Acquire(ctx, "media5-b"); got != "" {
		t.Fatalf("the second session after the first one's turn ended: %q, want the desktop", got)
	}
	c.EndTurn("media5-b")
	media5ThroughDsh(t)
}
