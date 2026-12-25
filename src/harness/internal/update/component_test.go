package update_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	bootlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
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
	return newHostRigWith(t, cfg, enabled, update.Host{Running: "1.0.0",
		Executable: func() (string, error) { return "", context.Canceled }}, nil)
}

func newHostRigWith(t *testing.T, cfg update.Config, enabled bool, h update.Host, data *bootlaunch.Data) hostRig {
	t.Helper()
	return mountHost(t, rigSpec{cfg: cfg, enabled: enabled, host: h, data: data})
}

// rigSpec is one mount of update.check: db nil is a fresh home database,
// rollout is the feed's percentage (nil has none), and named is the channel the
// feed's manifest names ("" is the configured one).
type rigSpec struct {
	cfg     update.Config
	enabled bool
	host    update.Host
	data    *bootlaunch.Data
	rollout *int
	named   string
	db      kv.DB
}

func mountHost(t *testing.T, s rigSpec) hostRig {
	t.Helper()
	cfg, enabled, h, data := s.cfg, s.enabled, s.host, s.data
	db := s.db
	if db == nil {
		db = openHome(t, filepath.Join(t.TempDir(), "home.db"))
	}
	f := updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: "2.0.0", Rollout: s.rollout, Channel: cfg.Channel, ManifestChannel: s.named})
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.UpdateCheck: {Enabled: enabled, Endpoint: f.Origin()}}}, nil)
	clk := clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	root := cordis.New()
	t.Cleanup(root.Dispose)
	deps, err := root.Apply("deps", func(c *cordis.Context) error {
		if _, err := egress.Key.Provide(c, egresstest.New(t, f.Origin()).Service()); err != nil {
			return err
		}
		if data != nil {
			if _, err := bootlaunch.DataKey.Provide(c, *data); err != nil {
				return err
			}
		}
		if _, err := kv.DBKey.Provide(c, db); err != nil {
			return err
		}
		_, err := sharing.ConfiguredKey.Provide(c, gate)
		return err
	})
	if err != nil || deps.Wait() != nil {
		t.Fatal(err)
	}
	h.Clock, h.Root = clk, updatefeed.TrustRoot()
	comp := update.NewComponent(func() update.Host { return h })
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

// The sharing gate decides for the schedule: with update-check off, or after
// the off-switch withdraws the permit, a scheduled check makes no request and
// the status shows the automatic check off. "Check now" is an explicit request
// (DH-ADR-27, DH-T-WEBAPP-15): it still runs with the off-switch set, reading
// only the manifest at the configured endpoint.
func TestUpdateCheckFollowsTheSharingGate(t *testing.T) {
	r := newHostRig(t, update.Config{Check: true}, false)
	update.SetJitter(t, 0)
	expectWait(t, r.clk, r.c, update.StartDelay)
	if n := len(r.feed.Requests()); n != 0 || r.c.Status().Notice() {
		t.Fatalf("kind off: %d requests, %+v", n, r.c.Status())
	}

	r = newHostRig(t, update.Config{Check: true}, true)
	expectWait(t, r.clk, r.c, update.StartDelay)
	if !r.c.Status().Automatic {
		t.Fatal("the automatic check shows as off while it is on")
	}
	r.gate.SetOff(true)
	if r.c.Status().Automatic {
		t.Fatal("the automatic check shows as on with the off-switch set")
	}
	expectWait(t, r.clk, r.c, update.Interval)
	if n := len(r.feed.Requests()); n != 2 {
		t.Fatalf("requests after the off-switch = %q", r.feed.Requests())
	}
	if s, err := r.c.Check(context.Background()); err != nil || !s.Notice() {
		t.Fatalf("check now with the off-switch set: %+v, %v", s, err)
	}
	want := []string{update.ManifestFile, update.ManifestSigFile, update.ManifestFile, update.ManifestSigFile}
	if got := r.feed.Requests(); !slices.Equal(got, want) {
		t.Fatalf("requests = %q, want the manifest and signature only", got)
	}
}

// Check now with no configured endpoint has no source and sends nothing.
func TestCheckNowWithoutAnEndpointHasNoSource(t *testing.T) {
	r := newHostRig(t, update.Config{}, true)
	r.gate.Configure(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.UpdateCheck: {Enabled: true}}})
	_, err := r.c.Check(context.Background())
	wantReason(t, err, update.ReasonNoSource)
	if n := len(r.feed.Requests()); n != 0 {
		t.Fatalf("requests = %q", r.feed.Requests())
	}
}

// Item 8: the running version is the launch data's release version (what the
// linker stamps), not the module version, so a release is compared as itself.
func TestTheCheckerRunsAsTheLaunchedRelease(t *testing.T) {
	r := newHostRigWith(t, update.Config{}, true, update.Host{}, &bootlaunch.Data{Version: "2.0.0"})
	s, err := r.c.Check(context.Background())
	if err != nil || s.Running != "2.0.0" || s.Result != update.ResultCurrent || s.Notice() {
		t.Fatalf("status = %+v, %v; want 2.0.0 current against a 2.0.0 feed", s, err)
	}
}

// Item 10: a program file that cannot be found or read leaves the baseline
// unknown, and the status says so instead of a healthy "no restart pending".
func TestAnUnreadableProgramFileShowsRestartDetectionUnavailable(t *testing.T) {
	for name, exe := range map[string]func() (string, error){
		"lookup": func() (string, error) { return "", errors.New("no executable") },
		"read":   func() (string, error) { return filepath.Join(t.TempDir(), "missing"), nil },
	} {
		r := newHostRigWith(t, update.Config{}, true, update.Host{Running: "1.0.0", Executable: exe}, nil)
		if s := r.c.Status(); s.Baseline == "" || s.RestartPending {
			t.Fatalf("%s failure: %+v", name, s)
		}
	}
}

// After `dsh update` replaces the program file, the host notices within
// ImagePoll and tells its status readers: RestartPending without navigation.
func TestAReplacedProgramFileRaisesRestartPending(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(exe, []byte("build N"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := newHostRigWith(t, update.Config{}, true, update.Host{Running: "1.0.0",
		Executable: func() (string, error) { return exe, nil }}, nil)
	if s := r.c.Status(); s.RestartPending || s.Baseline != "" {
		t.Fatalf("at start: %+v", s)
	}
	changed := r.c.Changed()
	if !r.clk.BlockUntil(1, 5*time.Second) {
		t.Fatal("the image watch set no timer")
	}
	replaceProgram(t, exe)
	expectRestartNotice(t, r.clk, r.c, changed)
}

// A swap between the start-time image and the watch's first look is still a
// swap: the watch compares with the image, not with the file it finds.
func TestAProgramReplacedBeforeTheWatchStartsRaisesRestartPending(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(exe, []byte("build N"), 0o755); err != nil {
		t.Fatal(err)
	}
	img, err := update.OpenImage(exe)
	if err != nil {
		t.Fatal(err)
	}
	replaceProgram(t, exe)

	c := &update.Checker{Running: "1.0.0", Image: img}
	changed := c.Changed()
	clk := clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); update.WatchImage(ctx, clk, c) }()
	t.Cleanup(func() { cancel(); <-done })
	if !clk.BlockUntil(1, 5*time.Second) {
		t.Fatal("the image watch set no timer")
	}
	expectRestartNotice(t, clk, c, changed)
}

// replaceProgram renames a new file over exe, as `dsh update` does.
func replaceProgram(t *testing.T, exe string) {
	t.Helper()
	next := exe + ".new"
	if err := os.WriteFile(next, []byte("build N+1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, exe); err != nil {
		t.Fatal(err)
	}
}

// expectRestartNotice passes one ImagePoll and wants changed closed and
// RestartPending set.
func expectRestartNotice(t *testing.T, clk *clock.Manual, c *update.Checker, changed <-chan struct{}) {
	t.Helper()
	clk.Advance(update.ImagePoll)
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("no notice after the program file was replaced")
	}
	if !c.Status().RestartPending {
		t.Fatal("RestartPending is false after the program file was replaced")
	}
}

// The schedule and "check now" read the configured channel's directory and
// refuse a verified release that names another channel.
func TestTheCheckerReadsItsChannelAndRefusesAnother(t *testing.T) {
	for _, tc := range []struct {
		name, channel, named string
		reason               herr.Reason
	}{
		{"nightly", "nightly", "", ""},
		{"stable feed serving a nightly release", "", "nightly", update.ReasonManifest},
		{"nightly feed serving a stable release", "nightly", "stable", update.ReasonManifest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := mountHost(t, rigSpec{cfg: update.Config{Check: true, Channel: tc.channel}, enabled: true, named: tc.named,
				host: update.Host{Running: "1.0.0", Executable: func() (string, error) { return "", context.Canceled }}})
			expectWait(t, r.clk, r.c, update.StartDelay)
			auto := r.c.Status()
			s, err := r.c.Check(context.Background())
			if tc.reason == "" {
				if err != nil || !s.Notice() || !auto.Notice() || s.Channel != tc.channel {
					t.Fatalf("automatic %+v, check now %+v, %v; want the %s release", auto, s, err, tc.channel)
				}
				return
			}
			wantReason(t, err, tc.reason)
			for _, s := range []update.Status{auto, s} {
				if s.Result != update.ResultRefused || s.Notice() || s.Available != "" {
					t.Fatalf("status = %+v, want refused and no release named", s)
				}
			}
		})
	}
}

// The host's channel setting is held to the channels dsh update takes: on any
// other, even one whose feed serves a release properly signed for it, both
// checks send nothing and name the channel, so no notice offers a command the
// CLI refuses.
func TestAnUnsupportedChannelSendsNothing(t *testing.T) {
	r := mountHost(t, rigSpec{cfg: update.Config{Check: true, Channel: "beta"}, enabled: true,
		host: update.Host{Running: "1.0.0", Executable: func() (string, error) { return "", context.Canceled }}})
	expectWait(t, r.clk, r.c, update.StartDelay)
	auto := r.c.Status()
	now, err := r.c.Check(context.Background())
	wantReason(t, err, update.ReasonNoSource)
	for _, s := range []update.Status{auto, now} {
		if s.Result != update.ResultNone || s.Notice() || !strings.Contains(s.Detail, `"beta" is not one of stable, nightly`) {
			t.Fatalf("status = %+v, want no source, no notice and the channel named", s)
		}
	}
	if got := r.feed.Requests(); len(got) != 0 {
		t.Fatalf("requests = %q, want none", got)
	}
}

// openHome is a home database at path, closed when the test ends.
func openHome(t *testing.T, path string) kv.DB {
	t.Helper()
	st, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return kv.DB(st)
}

type failingRand struct{ t *testing.T }

func (r failingRand) Read([]byte) (int, error) {
	r.t.Error("a later start drew its rollout number again")
	return 0, errors.New("no randomness")
}

// DH-ADR-ELECTRONUPDATER-4: the installation draws its rollout number once and
// keeps it in the home database; a restart reads it back and never redraws.
// A byte whose low seven bits are 100 or more is redrawn, not folded.
func TestTheRolloutDrawIsStoredOnceAndKeptAcrossRestarts(t *testing.T) {
	rollout := 30
	db := openHome(t, filepath.Join(t.TempDir(), "home.db"))
	spec := rigSpec{cfg: update.Config{Check: true}, enabled: true, rollout: &rollout, db: db,
		host: update.Host{Running: "1.0.0", Executable: func() (string, error) { return "", context.Canceled },
			Rand: bytes.NewReader([]byte{0xe4, 29})}}
	first := mountHost(t, spec)
	expectWait(t, first.clk, first.c, update.StartDelay)
	if !first.c.Status().Notice() {
		t.Fatalf("draw 29 against rollout 30: %+v, want the notice", first.c.Status())
	}
	spec.host.Rand = failingRand{t}
	again := mountHost(t, spec)
	expectWait(t, again.clk, again.c, update.StartDelay)
	if !again.c.Status().Notice() {
		t.Fatalf("after a restart: %+v, want the stored draw 29 to keep the notice", again.c.Status())
	}
}

// The automatic check notifies only when the draw is below the percentage;
// check now ignores the percentage.
func TestTheRolloutPercentageBoundaries(t *testing.T) {
	for _, tc := range []struct {
		draw    byte
		rollout int
		notice  bool
	}{{29, 30, true}, {30, 30, false}, {0, 0, false}, {99, 100, true}} {
		rollout := tc.rollout
		r := mountHost(t, rigSpec{cfg: update.Config{Check: true}, enabled: true, rollout: &rollout,
			host: update.Host{Running: "1.0.0", Executable: func() (string, error) { return "", context.Canceled },
				Rand: bytes.NewReader([]byte{tc.draw})}})
		expectWait(t, r.clk, r.c, update.StartDelay)
		if got := r.c.Status().Notice(); got != tc.notice {
			t.Errorf("draw %d, rollout %d: automatic notice %v, want %v", tc.draw, tc.rollout, got, tc.notice)
		}
		if s, err := r.c.Check(context.Background()); err != nil || !s.Notice() {
			t.Errorf("draw %d, rollout %d: check now %+v, %v; want the notice", tc.draw, tc.rollout, s, err)
		}
	}
}

// A stored number that is not a draw is reported and kept, never redrawn; a
// draw that fails stores nothing, so the next start draws.
func TestTheStoredDrawIsNeitherRedrawnNorHalfWritten(t *testing.T) {
	ctx := context.Background()
	db := openHome(t, filepath.Join(t.TempDir(), "home.db"))
	if _, err := update.StoredDraw(ctx, db, bytes.NewReader(nil), nil); err == nil {
		t.Fatal("a draw without randomness succeeded")
	}
	if got, err := update.StoredDraw(ctx, db, bytes.NewReader([]byte{42}), nil); err != nil || got != 42 {
		t.Fatalf("the draw after a failed one = %d, %v; want 42", got, err)
	}
	type record struct {
		Draw int `json:"draw"`
	}
	ns, err := kv.Open(ctx, db, kv.Spec[record]{Namespace: update.DrawNamespace, Version: 1, Authority: kv.Authoritative, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	if err := ns.Update(ctx, func(tx *kv.Txn[record]) error { return tx.Put("rollout-draw", record{Draw: 100}) }); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := update.StoredDraw(ctx, db, failingRand{t}, nil); err == nil || !strings.Contains(err.Error(), "draw 100 is outside 0 to 99") {
			t.Fatalf("err = %v, want the stored number refused", err)
		}
	}
}
