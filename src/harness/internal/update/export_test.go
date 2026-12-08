package update

import (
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
