package scenario

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
)

// The computer-use desktop the scenarios drive works against the stub's
// computer recipe started over stdio, as the real driver is: a driver missing
// the recipe fails the preflight naming what is missing and is stopped; the
// lease (also between seams sharing only the lock file, as two dsh processes
// do), policy, guard, stale-ref and cleanup answers are the seam's.
func TestComputerUseOverStub(t *testing.T) {
	ctx := t.Context()
	bin := stubmcp.Build(t)
	lease := filepath.Join(t.TempDir(), "desktop.lock")
	if _, err := startComputerUse(ctx, []string{bin}, nil, lease); err == nil || !strings.Contains(err.Error(), "list_apps") ||
		ReasonOf(err) != "computer/unavailable" {
		t.Fatalf("a driver without the recipe: %v", err)
	}
	if _, err := StartComputerUse(ctx, []string{filepath.Join(t.TempDir(), "no-such-driver")}, nil); ReasonOf(err) != "computer/unavailable" {
		t.Fatalf("a wrong driver path: %v", err)
	}
	c, err := startComputerUse(ctx, append([]string{bin}, stubmcp.Options{Computer: &stubmcp.Computer{}}.Flags()...), []string{"com.apple.Notes"}, lease)
	if err != nil {
		t.Fatal(err)
	}
	if st := c.Status(); !st.Available || st.Version != "0.28.0" || c.RecipeMissing() != "" {
		t.Fatalf("status %+v, missing %q", st, c.RecipeMissing())
	}
	apps, err := c.Apps(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]ComputerApp{}
	for _, a := range apps {
		by[a.Identity] = a
	}
	notes, term := by["com.apple.Notes"], by["com.apple.Terminal"]
	if _, err := c.Windows(ctx, "a", term.ID); err == nil {
		t.Fatal("the guard listed a terminal's windows")
	}
	ws, err := c.Windows(ctx, "a", notes.ID)
	if err != nil || len(ws) != 1 {
		t.Fatalf("Notes windows %v, %v", ws, err)
	}
	win := ws[0]
	_, old, err := c.Snapshot(ctx, "a", notes.ID, win)
	if err != nil || len(old) != 2 {
		t.Fatalf("snapshot %v, %v", old, err)
	}
	text, refs, err := c.Snapshot(ctx, "a", notes.ID, win)
	if err != nil || !strings.Contains(text, "Save") || refs[0] == old[0] {
		t.Fatalf("second snapshot %q %v, %v", text, refs, err)
	}
	if w, h, n, err := c.Screenshot(ctx, "a", notes.ID, win); err != nil || w != 4 || h != 3 || n == 0 {
		t.Fatalf("screenshot %dx%d %d, %v", w, h, n, err)
	}
	if v, _, _ := c.ClickPolicy(ctx, "a", notes.ID, win); v != "allow" {
		t.Fatalf("granted Notes: %s", v)
	}
	if v, k, name := c.ClickPolicy(ctx, "a", term.ID, "21"); v != "ask" || k != "application" || name != "cua-driver:com.apple.Terminal" {
		t.Fatalf("Terminal: %s %s %s", v, k, name)
	}
	for what, do := range map[string]func() (string, error){
		"click":  func() (string, error) { return c.Click(ctx, "a", notes.ID, win, refs[0]) },
		"type":   func() (string, error) { return c.Type(ctx, "a", notes.ID, win, refs[1], "milk") },
		"chord":  func() (string, error) { return c.Key(ctx, "a", notes.ID, win, "cmd+a") },
		"scroll": func() (string, error) { return c.Scroll(ctx, "a", notes.ID, win, refs[1], 3) },
	} {
		if code, err := do(); err != nil {
			t.Fatalf("%s: %s %v", what, code, err)
		}
	}
	if code, _ := c.Click(ctx, "a", notes.ID, win, old[0]); code != "computer/stale-reference" {
		t.Fatalf("an earlier snapshot's ref: %q", code)
	}
	if !strings.HasPrefix(c.Status().LeaseHolder, "a#") || c.Acquire(ctx, "b") != "computer/busy" {
		t.Fatalf("lease: %+v", c.Status())
	}
	if code, err := c.AcquireElsewhere(ctx, "b"); err != nil || code != "computer/busy" {
		t.Fatalf("a second seam on the lease file: %q, %v", code, err)
	}
	if code, err := c.ClickAt(ctx, "a", notes.ID, win, 2, 1); err != nil {
		t.Fatalf("a click at a point of the screenshot: %s %v", code, err)
	}
	// The driver's own answer to a token it no longer knows, past the seam.
	if code, err := c.DriverClick(ctx, notes.ID, win, old[0]); code != "computer/stale-reference" {
		t.Fatalf("the driver on an earlier token: %q, %v", code, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Click(cancelled, "a", notes.ID, win, refs[0]); err == nil || !strings.Contains(err.Error(), "observe before retrying") {
		t.Fatalf("a cancelled click: %v", err)
	}
	if pid := c.DriverPid(); pid <= 0 || !strings.Contains(c.Diagnostics(), fmt.Sprintf("driver pid %d;", pid)) {
		t.Fatalf("driver pid %d; diagnostics %s", pid, c.Diagnostics())
	}
	// A click whose context ended before it started never reaches the driver
	// in flight, and says so.
	if _, err := c.ClickAtCancelledInFlight(cancelled, "a", notes.ID, win, 2, 1, 10*time.Second); err == nil ||
		!strings.Contains(err.Error(), "before the click reached the driver") && !strings.Contains(err.Error(), "returned before it was cancelled in flight") {
		t.Fatalf("a click cancelled before it started: %v", err)
	}
	c.EndTurn("a")
	if code := c.Acquire(ctx, "b"); code != "" {
		t.Fatalf("after the holder's turn ended: %q", code)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("%v (%s)", err, c.Diagnostics())
	}
}
