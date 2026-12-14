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
// connection (a restart, or a changed tool listing) withdraws availability and
// is checked again, over a Driver bound to that connection, before it is
// available; a replacement that fails the check is stopped as at start.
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
	// check runs the start check on connection gen only. A check that failed
	// because the connection was replaced under it is not the driver's fault:
	// superseded says so, and the replacement is checked in its turn.
	check := func(gen int) (superseded bool, err error) {
		if err = a.Start(ctx, FleetDriverAt(f, e.Name, gen)); err == nil {
			return false, nil
		}
		st, ok := f.Status(e.Name)
		return ok && st.State == fleet.Connected && st.Generation != gen, err
	}
	gen := 0
	for {
		st, _ := f.Status(e.Name)
		gen = st.Generation
		superseded, err := check(gen)
		if err == nil {
			break
		}
		if !superseded {
			unwatch()
			return nil, errors.Join(err, discard(ctx, f, a, r, e.Name))
		}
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
					// Start withdraws availability first; until it passes, the
					// adapter's Driver is bound to the previous connection and
					// refuses, so nothing reaches the unchecked replacement.
					if superseded, err := check(gen); err != nil && !superseded {
						_ = discard(ctx, f, a, r, e.Name)
						return
					}
				default:
					a.Fail(fmt.Sprintf("%s is %s: %s", r.Driver, st.State, st.Message))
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
