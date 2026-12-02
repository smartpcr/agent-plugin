package subagent

import (
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// Refusing is closed once the manager behind rt has begun unloading, so every
// later Start is refused with ErrInactive: the signal a test waits on instead of
// polling Start (M1-G-GATE-13).
func Refusing(rt Runtime) <-chan struct{} { return rt.(*manager).refusing }

// SetTrace installs fn as the settle-point recorder of the manager behind rt:
// fn is called at S1 to S7 with the child, the point and a detail. Call it
// before the first Start.
func SetTrace(rt Runtime, fn func(child session.ID, point, detail string)) {
	rt.(*manager).trace = fn
}

// SetFault makes every ledger append of the manager behind rt first call fn
// with the event type; an error fails the append. Call it before the first
// Start; fn must be safe for concurrent use.
func SetFault(rt Runtime, fn func(typ string) error) { rt.(*manager).fault = fn }

// SetRetry sets the first wait of S5's retry.
func SetRetry(rt Runtime, d time.Duration) { rt.(*manager).retry = d }

// WatchRoots installs, under ctx, the closer the component installs: every
// agent created as a root first closes the runs its ledger left open.
func WatchRoots(ctx *cordis.Context, rt Runtime) error {
	_, err := rt.(*manager).watchRoots(ctx)
	return err
}

// CloseAll unloads the manager behind rt as its component's unload does: new
// runs are refused and every run is released and settled before it returns.
func CloseAll(rt Runtime) { rt.(*manager).closeAll() }
