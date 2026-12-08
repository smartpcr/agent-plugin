package update_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

type hostRig struct {
	feed *updatefeed.Feed
	gate *sharing.Gate
	clk  *clock.Manual
	c    *update.Checker
}

// newHostRig mounts update.check over a sharing gate whose update-check kind
// points at a test feed, with a fake clock.
func newHostRig(t *testing.T, cfg update.Config, enabled bool) hostRig {
	t.Helper()
	f := updatefeed.New(t, updatefeed.Options{Version: "2.0.0"})
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.UpdateCheck: {Enabled: enabled, Endpoint: f.Origin()}}}, nil)
	clk := clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	root := cordis.New()
	t.Cleanup(root.Dispose)
	deps, err := root.Apply("deps", func(c *cordis.Context) error {
		if _, err := egress.Key.Provide(c, egresstest.New(t, f.Origin()).Service()); err != nil {
			return err
		}
		_, err := sharing.ConfiguredKey.Provide(c, gate)
		return err
	})
	if err != nil || deps.Wait() != nil {
		t.Fatal(err)
	}
	comp := update.NewComponent(func() update.Host {
		return update.Host{Clock: clk, Running: "1.0.0", Root: updatefeed.TrustRoot(),
			Executable: func() (string, error) { return "", context.Canceled }}
	})
	fiber, err := root.Use(comp, cfg)
	if err != nil || fiber.Wait() != nil {
		t.Fatalf("update.check: %v", err)
	}
	c, err := update.StatusKey.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	return hostRig{f, gate, clk, c}
}

// Scenario "Check is a sender": off, the host idles past the interval and the
// feed sees nothing; on, one check asks for the manifest and its signature only.
func TestUpdateCheckOffMakesNoRequest(t *testing.T) {
	r := newHostRig(t, update.Config{}, true)
	r.clk.Advance(update.StartDelay + update.Interval + update.Jitter)
	if r.clk.Waiters() != 0 || len(r.feed.Requests()) != 0 {
		t.Fatalf("off: %d timers, requests %q", r.clk.Waiters(), r.feed.Requests())
	}
	if s := r.c.Status(); s.Result != update.ResultNone || s.Notice() || s.Running != "1.0.0" {
		t.Fatalf("off: %+v", s)
	}
}

func TestUpdateCheckOnReadsOnlyTheManifest(t *testing.T) {
	r := newHostRig(t, update.Config{Check: true}, true)
	expectWait(t, r.clk, r.c, update.StartDelay)
	if got := r.feed.Requests(); !slices.Equal(got, []string{update.ManifestFile, update.ManifestSigFile}) {
		t.Fatalf("requests = %q", got)
	}
	if s := r.c.Status(); s.Result != update.ResultAvailable || s.Available != "2.0.0" || !s.Notice() {
		t.Fatalf("status = %+v", s)
	}
}

// The sharing gate decides: with update-check off, or after the off-switch
// withdraws the permit, a scheduled check makes no request and shows no notice.
func TestUpdateCheckFollowsTheSharingGate(t *testing.T) {
	r := newHostRig(t, update.Config{Check: true}, false)
	update.SetJitter(t, 0)
	expectWait(t, r.clk, r.c, update.StartDelay)
	if n := len(r.feed.Requests()); n != 0 || r.c.Status().Notice() {
		t.Fatalf("kind off: %d requests, %+v", n, r.c.Status())
	}

	r = newHostRig(t, update.Config{Check: true}, true)
	expectWait(t, r.clk, r.c, update.StartDelay)
	r.gate.SetOff(true)
	if s, err := r.c.Check(context.Background()); err == nil || s.Notice() {
		t.Fatalf("off-switch: %+v, %v", s, err)
	}
	expectWait(t, r.clk, r.c, update.Interval)
	if n := len(r.feed.Requests()); n != 2 {
		t.Fatalf("requests after the off-switch = %q", r.feed.Requests())
	}
}
