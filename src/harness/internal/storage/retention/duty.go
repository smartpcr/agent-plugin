package retention

import (
	"context"
	"time"
)

// DutyName is the home-wide duty collection runs as (DH-D-STORAGE-9): one
// instance of the home holds it and runs a round at most once per
// Config.Interval.
const DutyName = "storage-retention"

// MaxPoll bounds how long Schedule waits between asking for the duty, so an
// instance takes it over soon after its holder dies.
const MaxPoll = 10 * time.Minute

// DutyRunner runs fn as duty name on one instance of the home, at most once per
// every; (*sqlite.Store).RunDuty is one.
type DutyRunner interface {
	RunDuty(ctx context.Context, name string, every time.Duration, fn func(context.Context) error) (bool, error)
}

// RunDuty runs one round (Run, registered steps included) under the duty lease
// of d when it is due, and reports whether it ran.
func (c *Collector) RunDuty(ctx context.Context, d DutyRunner) (bool, error) {
	return d.RunDuty(ctx, DutyName, c.cfg.Interval, func(ctx context.Context) error {
		_, err := c.Run(ctx)
		return err
	})
}

// Schedule asks for the duty after first, so the areas of the launch have
// registered their steps, and then every min(Config.Interval, MaxPoll) until
// ctx ends or stop is called; stop waits for a running round. A failed round is
// reported to onErr (nil: dropped) and tried again at the next poll.
func (c *Collector) Schedule(ctx context.Context, d DutyRunner, first time.Duration, onErr func(error)) (stop func()) {
	poll := MaxPoll
	if c.cfg.Interval > 0 && c.cfg.Interval < poll {
		poll = c.cfg.Interval
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTimer(first)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, err := c.RunDuty(ctx, d); err != nil && ctx.Err() == nil && onErr != nil {
				onErr(err)
			}
			t.Reset(poll)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
