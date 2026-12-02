package scenario

import (
	"context"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

// Until polls fact (procwait.Until) until it holds and fails t (t.Fatal, from the
// calling test goroutine) when it does not hold within the bound
// context.WithTimeout(t.Context(), within). A scenario waits with it on a fact
// about a real process, socket, file or browser, never with time.Sleep (QG-4).
func Until(t testing.TB, within time.Duration, fact func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	procwait.Until(ctx, t, fact)
}

// Poll is procwait.Poll: it checks fact at once and then every procwait.Interval
// until it holds, and returns an error naming ctx's cause when ctx ends first (or
// procwait.DefaultTimeout passes when ctx has no deadline).
func Poll(ctx context.Context, fact func() bool) error {
	return procwait.Poll(ctx, fact)
}
