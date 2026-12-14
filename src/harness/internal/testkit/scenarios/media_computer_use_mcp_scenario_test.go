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

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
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
// session's access is computer/busy; a second process, with its own driver and
// seam on the user's desktop lease file, is computer/busy too, and takes the
// desktop once the first session's turn ends. Then the same steps run through
// the dsh binary, which starts the driver under its own sandbox policy and
// answers every call through the tool pipeline and the owner answerer
// (media5ThroughDsh). Cleanup:
// the slot is released, the driver stopped and its stop confirmed, even when
// the scenario fails.
//
// Inputs: DSH_CUA_DRIVER, the driver's command line; DSH_CUA_DRIVER_OS, the
// operating systems the driver runs on (comma separated, darwin by default);
// and media5ThroughDsh's.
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
	// A second process, with its own driver, contends for the desktop lease
	// file: busy while this session's turn holds it, granted once it ends.
	goFile := filepath.Join(t.TempDir(), "turn-ended")
	h := launcher.Spawn(t, launcher.Program{Argv: []string{os.Args[0]}, Env: []string{cuaLeaseEnv + "=" + goFile}})
	first := awaitLine(t, h, "first ")
	if first != `"computer/busy"` {
		t.Fatalf("a second process's access to the leased desktop: %s, want computer/busy\n%s", first, h.Stderr.String())
	}
	c.EndTurn("media5-a")
	if err := os.WriteFile(goFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if after := awaitLine(t, h, "after "); after != `""` {
		t.Fatalf("the second process after the first turn ended: %s, want the desktop\n%s", after, h.Stderr.String())
	}
	if !h.Await(time.Minute) || strings.Contains(h.Stdout.String(), "error ") {
		t.Fatalf("the second process did not end cleanly:\n%s\n%s", h.Stdout.String(), h.Stderr.String())
	}
	media5ThroughDsh(t)
}

// cuaLeaseEnv names, in a re-exec of this binary, the file whose creation ends
// the first process's turn: the re-exec is the second dsh process of
// DH-E-MEDIA-5 (holdDesktop).
const cuaLeaseEnv = "DSH_SCENARIO_CUA_LEASE_TURN_ENDED"

func init() {
	if goFile := os.Getenv(cuaLeaseEnv); goFile != "" {
		helperRole = func() int { return holdDesktop(goFile) }
	}
}

// holdDesktop starts its own driver and seam on the user's desktop lease file,
// prints the reason code of taking the desktop ("first"), waits for goFile, and
// prints the code of taking it again ("after"); a failure prints "error".
func holdDesktop(goFile string) (code int) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	c, err := scenario.StartComputerUse(ctx, strings.Fields(os.Getenv("DSH_CUA_DRIVER")), nil)
	if err != nil {
		fmt.Println("error", err)
		return 1
	}
	defer func() {
		if err := c.Close(); err != nil {
			fmt.Println("error", err)
			code = 1
		}
	}()
	fmt.Printf("first %q\n", c.Acquire(ctx, "media5-other"))
	for {
		if _, err := os.Stat(goFile); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			fmt.Println("error", ctx.Err())
			return 1
		case <-time.After(100 * time.Millisecond):
		}
	}
	fmt.Printf("after %q\n", c.Acquire(ctx, "media5-other"))
	return 0
}

// awaitLine waits for h to print a line starting with prefix and returns the
// rest of it.
func awaitLine(t *testing.T, h *launcher.Host, prefix string) string {
	t.Helper()
	deadline := time.After(2 * time.Minute)
	for {
		for _, l := range strings.Split(h.Stdout.String(), "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(l), prefix); ok {
				return rest
			}
			if strings.HasPrefix(l, "error ") {
				t.Fatalf("the second process: %s\n%s", l, h.Stderr.String())
			}
		}
		select {
		case <-deadline:
			t.Fatalf("the second process printed no %q line:\n%s\n%s", prefix, h.Stdout.String(), h.Stderr.String())
		case <-h.Process.Exited():
			if !strings.Contains(h.Stdout.String(), prefix) {
				t.Fatalf("the second process ended without a %q line:\n%s\n%s", prefix, h.Stdout.String(), h.Stderr.String())
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
}
