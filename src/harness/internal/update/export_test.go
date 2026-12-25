package update

import (
	"context"
	"io"
	"os"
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

// ImageSettle is how old a change time must be to be relied on.
const ImageSettle = imageSettle

// SystemChangeTime is the running platform's change time of f.
func SystemChangeTime(f *os.File) time.Time { return changeTime(f) }

// OpenImageAt is OpenImage with the file system's change time and the clock
// given by ctime and now; reads counts the whole-file reads, the first included.
func OpenImageAt(path string, ctime, now func() time.Time) (img *Image, reads *int, err error) {
	n := 0
	img, err = openImage(path, imageProbe{ctime: func(*os.File) time.Time { return ctime() }, now: now,
		digest: func(r io.Reader) (string, error) { n++; return sha256Hex(r) }})
	return img, &n, err
}

// ParseVersionLine reads the version from a program's --version output.
func ParseVersionLine(out string) (string, error) { return parseVersionLine(out) }
