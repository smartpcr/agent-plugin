package scenario

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Until returns, without failing t, once the fact holds.
func TestUntilReturnsOnceTheFactHolds(t *testing.T) {
	calls := 0
	Until(t, 30*time.Second, func() bool {
		calls++
		return calls >= 3
	})
	if calls != 3 {
		t.Errorf("the fact was checked %d times, want 3 (until it held)", calls)
	}
}

// Until fails t fatally (procwait.Until's t.Fatal) when the fact never holds
// within its bound: the recorder's Fatal ends the goroutine, so the statement
// after Until never runs.
func TestUntilFailsFatallyWhenTheFactNeverHolds(t *testing.T) {
	const within = 50 * time.Millisecond
	r := &recorder{TB: t}
	finished := make(chan struct{})
	returned := false
	t.Cleanup(func() {
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("the goroutine running Until was not released")
		}
	})
	go func() {
		defer close(finished)
		Until(r, within, func() bool { return false })
		returned = true
	}()
	select {
	case <-finished:
	case <-time.After(within + 10*time.Second):
		t.Fatalf("Until did not end within its bound %s", within)
	}
	if returned {
		t.Error("Until returned normally on a fact that never held")
	}
	if !r.Failed() {
		t.Fatal("Until did not fail t")
	}
	if len(r.failures) != 1 || !strings.Contains(r.failures[0], "procwait: the fact did not hold") || !strings.Contains(r.failures[0], context.DeadlineExceeded.Error()) {
		t.Errorf("failures %q, want one procwait timeout", r.failures)
	}
}

// Poll ends with the context's cause when the context is cancelled, and does not
// check the fact again after that.
func TestPollHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := Poll(ctx, func() bool {
		calls++
		if calls == 2 {
			cancel()
		}
		return false
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Poll = %v, want context.Canceled", err)
	}
	if calls != 2 {
		t.Errorf("the fact was checked %d times, want 2 (none after the cancellation)", calls)
	}
}

// Poll returns nil once the fact holds.
func TestPollReturnsOnceTheFactHolds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	calls := 0
	if err := Poll(ctx, func() bool { calls++; return calls >= 2 }); err != nil {
		t.Fatalf("Poll = %v, want nil", err)
	}
}
