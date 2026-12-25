package webhook

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Recover runs rt's recovery of the deliveries of dead runtimes with resolve in
// place of its own.
func Recover(ctx context.Context, rt Runtime, resolve func(session.ID) (bool, error)) error {
	return rt.(*runtime).records.recover(ctx, resolve)
}

// OnSettled has f called after the rules of each delivery to rt have run.
func OnSettled(rt Runtime, f func()) {
	r := rt.(*runtime)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settled = f
}
