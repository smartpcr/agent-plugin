package schedule_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// carrier is a provided Activator that records the sessions it is asked for.
type carrier struct {
	mu  sync.Mutex
	got []session.ID
}

func (c *carrier) Activate(_ context.Context, s session.ID) (agent.Agent, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, s)
	return nil, func() {}, nil
}

func (c *carrier) calls() []session.ID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]session.ID(nil), c.got...)
}

// TestCarrierActivatorIsResolvedPerDelivery: jobs.schedule composed with a
// carrier provided before it loads, or after, activates through the carrier;
// once the carrier is gone a delivery falls back to the host's own activator.
func TestCarrierActivatorIsResolvedPerDelivery(t *testing.T) {
	for _, order := range []string{"carrier first", "schedule first"} {
		t.Run(order, func(t *testing.T) {
			root := cordis.New()
			root.Loggers().ClearExporters()
			t.Cleanup(root.Dispose)
			home := openHome(t, filepath.Join(t.TempDir(), "dsh.db"))
			sessions := session.NewService(root, home, session.Config{})
			if _, err := session.StoreKey.Provide(root, home); err != nil {
				t.Fatal(err)
			}
			if _, err := session.Key.Provide(root, sessions); err != nil {
				t.Fatal(err)
			}
			if _, err := agent.Agents.Provide(root, agent.NewRegistry(root)); err != nil {
				t.Fatal(err)
			}
			car := &carrier{}
			var drop func()
			provide := func() {
				d, err := schedule.ActivatorKey.Provide(root, car)
				if err != nil {
					t.Fatal(err)
				}
				drop = d.Dispose
			}
			if order == "carrier first" {
				provide()
			}
			f, err := root.Use(schedule.Component, schedule.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Wait(); err != nil {
				t.Fatal(err)
			}
			if order == "schedule first" {
				provide()
			}
			svc, ok := schedule.Key.Lookup(root)
			if !ok {
				t.Fatal("jobs.schedule did not provide its service")
			}
			c := &clock{now: t0}
			svc.Store().Now = c.Now
			in := &instance{sessions: sessions}
			target := in.coldSession(t)
			mustCreate(t, svc.Store(), schedule.Caller{Owner: "op"}, schedule.CreateRequest{Timing: every(time.Hour),
				Target: schedule.Target{Kind: schedule.TargetSession, Session: target}})

			c.Set(t0.Add(time.Hour))
			if o := fireOne(t, svc); o.Err != nil {
				t.Fatalf("delivery: %+v", o)
			}
			if got := car.calls(); len(got) != 1 || string(got[0]) != target {
				t.Fatalf("carrier activations = %v, want [%s]", got, target)
			}

			drop()
			c.Set(t0.Add(2*time.Hour + time.Minute))
			if o := fireOne(t, svc); o.Err != nil {
				t.Fatalf("delivery without a carrier: %+v", o)
			}
			if got := car.calls(); len(got) != 1 {
				t.Fatalf("a gone carrier was still asked: %v", got)
			}
		})
	}
}
