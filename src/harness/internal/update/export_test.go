package update

import (
	"context"
	"testing"
	"time"
)

// SetJitter fixes the schedule's jitter for the test.
func SetJitter(t *testing.T, d time.Duration) {
	old := jitter
	jitter = func() time.Duration { return d }
	t.Cleanup(func() { jitter = old })
}

// WithRename sets the rename the swap uses.
func (in Install) WithRename(f func(oldpath, newpath string) error) Install {
	in.rename = f
	return in
}

// CheckAutomatic runs a check as the schedule does, held to the rollout.
func (c *Checker) CheckAutomatic(ctx context.Context) (Status, error) { return c.run(ctx, false) }

// OnJoined runs f in a manual caller that joined an automatic check, after
// that check ended and before the caller writes the status.
func (c *Checker) OnJoined(f func()) { c.joined = f }
