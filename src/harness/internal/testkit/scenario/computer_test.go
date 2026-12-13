package scenario

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/computermcp"
)

// The computer-use desktop the scenarios drive works against the stub's
// computer recipe: the preflight passes, the lease, policy, stale-ref and
// cleanup answers are the seam's, and a driver missing a recipe tool fails the
// preflight naming it.
func TestComputerUseOverStub(t *testing.T) {
	ctx := t.Context()
	entry := func(c *stubmcp.Computer) fleet.Entry {
		return fleet.Entry{Name: computermcp.CuaDriver.Name, HTTP: stubmcp.HTTP(t, stubmcp.Options{Computer: c}).HTTP}
	}
	if _, err := startComputerUse(ctx, entry(&stubmcp.Computer{Omit: []string{"click"}}), nil); err == nil || !strings.Contains(err.Error(), "click") {
		t.Fatalf("a driver without click: %v", err)
	}
	c, err := startComputerUse(ctx, entry(&stubmcp.Computer{}), []string{"com.apple.Notes"})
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
	if len(notes.Windows) != 1 || len(term.Windows) != 1 {
		t.Fatalf("apps %+v", apps)
	}
	win := notes.Windows[0]
	refs, err := c.Snapshot(ctx, "a", notes.ID, win)
	if err != nil || len(refs) == 0 {
		t.Fatalf("snapshot %v, %v", refs, err)
	}
	if w, h, n, err := c.Screenshot(ctx, "a", notes.ID, win); err != nil || w != 4 || h != 3 || n == 0 {
		t.Fatalf("screenshot %dx%d %d, %v", w, h, n, err)
	}
	if v, _, _ := c.ClickPolicy(ctx, "a", notes.ID, win); v != "allow" {
		t.Fatalf("granted Notes: %s", v)
	}
	if v, k, name := c.ClickPolicy(ctx, "a", term.ID, term.Windows[0]); v != "ask" || k != "application" || name != "cua-driver:com.apple.Terminal" {
		t.Fatalf("Terminal: %s %s %s", v, k, name)
	}
	if code, err := c.Click(ctx, "a", notes.ID, win, refs[0]); err != nil {
		t.Fatalf("click: %s %v", code, err)
	}
	if code, _ := c.Click(ctx, "a", notes.ID, win, "never-listed"); code != "computer/stale-reference" {
		t.Fatalf("unlisted ref: %q", code)
	}
	if !strings.HasPrefix(c.Status().LeaseHolder, "a#") || c.Acquire(ctx, "b") != "computer/busy" {
		t.Fatalf("lease: %+v", c.Status())
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}
