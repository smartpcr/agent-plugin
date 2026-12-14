package computermcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
)

// Attach starts the driver entry e in f and runs a's start check over it. A
// driver that does not start, or fails the check, is stopped and its stop
// confirmed before Attach returns, so no process stays; a stays unavailable
// naming what is missing. Once the check passes, the adapter follows the
// entry's status until ctx ends, when the returned channel closes: a driver
// lost or failed makes it unavailable with the reason, and every new
// connection (a restart, or a changed tool listing) is checked again before it
// is available; a replacement that fails the check is stopped as at start.
func Attach(ctx context.Context, f *fleet.Fleet, a *Adapter, r Recipe, e fleet.Entry) (<-chan struct{}, error) {
	events := make(chan fleet.Status, 1)
	unwatch := f.Watch(func(name string, st fleet.Status) {
		if name != e.Name {
			return
		}
		// Only the latest status matters; this is the entry's one producer.
		select {
		case <-events:
		default:
		}
		events <- st
	})
	if err := f.Add(ctx, e); err != nil {
		unwatch()
		reason := fmt.Sprintf("%s did not start: %v", r.Driver, err)
		a.Fail(reason)
		return nil, errors.New(reason)
	}
	d := FleetDriver(f, e.Name)
	if err := a.Start(ctx, d); err != nil {
		unwatch()
		return nil, errors.Join(err, discard(ctx, f, a, r, e.Name))
	}
	gen := 0
	if st, ok := f.Status(e.Name); ok {
		gen = st.Generation
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer unwatch()
		for {
			select {
			case <-ctx.Done():
				return
			case st := <-events:
				switch st.State {
				case fleet.Reconnecting:
					a.Fail(fmt.Sprintf("%s was lost; restart %d is pending", r.Driver, st.Attempt))
				case fleet.Failed:
					a.Fail(fmt.Sprintf("%s ended: %s", r.Driver, st.Message))
					return
				case fleet.Connected:
					if st.Generation == gen {
						continue
					}
					gen = st.Generation
					if err := a.Start(ctx, d); err != nil {
						_ = discard(ctx, f, a, r, e.Name)
						return
					}
				}
			}
		}
	}()
	return done, nil
}

// discard stops the entry of a driver that failed the start check and confirms
// it ended; a stop that is not confirmed is added to the adapter's reason.
func discard(ctx context.Context, f *fleet.Fleet, a *Adapter, r Recipe, name string) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := f.Remove(sctx, name); err != nil {
		reason := fmt.Sprintf("%s; its stop is not confirmed: %v", a.Status().Reason, err)
		a.Fail(reason)
		return errors.New(reason)
	}
	return nil
}
