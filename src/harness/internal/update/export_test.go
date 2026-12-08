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
