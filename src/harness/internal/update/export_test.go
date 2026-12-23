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

// WatchImage is the program-file watch of the mounted component.
func WatchImage(ctx context.Context, clk Clock, c *Checker) { watchImage(ctx, clk, c) }

// OnJoined runs f in a manual caller that joined an automatic check, after
// that check ended and before the caller writes the status.
func (c *Checker) OnJoined(f func()) { c.joined = f }

// CountReads makes i take each look for settled, and counts the times it
// reads the whole file from here on.
func (i *Image) CountReads() *int {
	n, read := 0, i.digest
	i.settle = -time.Hour // whatever step the two clocks differ by
	i.digest = func(path string) (string, imageStat, error) { n++; return read(path) }
	return &n
}
