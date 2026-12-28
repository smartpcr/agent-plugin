package update_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

func checker(t *testing.T, f *updatefeed.Feed) *update.Checker {
	src := source(t, f)
	return &update.Checker{
		Dial:     func(context.Context, bool) (update.Source, func(), error) { return src, func() {}, nil },
		Verifier: verifier, Running: "1.0.0",
	}
}

// DH-T-ELECTRONUPDATER-2: a check requests the manifest and its signature and
// nothing else.
func TestACheckFetchesOnlyTheManifestAndItsSignature(t *testing.T) {
	f := updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: "1.2.0"})
	c := checker(t, f)
	if got := c.Status(); got.Result != update.ResultNone || got.Notice() {
		t.Fatalf("before a check: %+v", got)
	}
	s, err := c.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Result != update.ResultAvailable || s.Available != "1.2.0" || s.Running != "1.0.0" || !s.Notice() || s.CheckedAt.IsZero() {
		t.Fatalf("status = %+v", s)
	}
	if got := f.Requests(); !slices.Equal(got, []string{update.ManifestFile, update.ManifestSigFile}) {
		t.Fatalf("requests = %q", got)
	}
}

func TestATamperedOrForeignManifestIsRefusedWithoutANotice(t *testing.T) {
	for _, v := range []updatefeed.Variant{updatefeed.Tampered, updatefeed.ForeignKey} {
		t.Run(v.String(), func(t *testing.T) {
			s, err := checker(t, updatefeed.New(t, feedKeys(t), updatefeed.Options{Variant: v})).Check(context.Background())
			wantReason(t, err, update.ReasonSignature)
			if s.Result != update.ResultRefused || s.Notice() || s.Available != "" || s.Reason != string(update.ReasonSignature) {
				t.Fatalf("status = %+v", s)
			}
		})
	}
}

func TestNothingNewerOrNoArchiveForThisPlatformIsCurrent(t *testing.T) {
	c := checker(t, updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: "1.0.0"}))
	if s, err := c.Check(context.Background()); err != nil || s.Result != update.ResultCurrent || s.Notice() {
		t.Fatalf("same version: %+v, %v", s, err)
	}
	c = checker(t, updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: "2.0.0", Archives: map[string][]byte{"plan9/386": []byte("x")}}))
	if s, err := c.Check(context.Background()); err != nil || s.Result != update.ResultCurrent || s.Reason != string(update.ReasonNoPlatform) {
		t.Fatalf("no platform: %+v, %v", s, err)
	}
}

func TestMinimumVersionMarksAnUnsupportedInstall(t *testing.T) {
	c := checker(t, updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: "3.0.0", MinimumVersion: "2.0.0"}))
	if s, _ := c.Check(context.Background()); !s.Required || s.Result != update.ResultAvailable {
		t.Fatalf("status = %+v", s)
	}
}

// memFeed serves files from memory, so a check can run inside a synctest
// bubble.
type memFeed struct {
	files map[string][]byte
	mu    sync.Mutex
	reqs  []string
}

func (m *memFeed) RoundTrip(req *http.Request) (*http.Response, error) {
	name := path.Base(req.URL.Path)
	m.mu.Lock()
	m.reqs = append(m.reqs, name)
	m.mu.Unlock()
	data, ok := m.files[name]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(bytes.NewReader(nil)), Request: req}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(data)), Request: req}, nil
}

// A manual check joins the check in flight rather than starting a second one.
func TestAManualCheckJoinsTheCheckInFlight(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		files, err := updatefeed.Build(feedKeys(t), updatefeed.Options{Channel: "stable", Version: "2.0.0",
			Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: []byte("x")}})
		if err != nil {
			t.Fatal(err)
		}
		feed := &memFeed{files: files}
		src := update.Source{Base: "https://updates.invalid/stable", Client: &http.Client{Transport: feed}}
		var dials atomic.Int32
		gate := make(chan struct{})
		c := &update.Checker{Verifier: verifier, Running: "1.0.0",
			Dial: func(context.Context, bool) (update.Source, func(), error) {
				dials.Add(1)
				<-gate
				return src, func() {}, nil
			}}
		var wg sync.WaitGroup
		results := make([]update.Status, 3)
		for i := range results {
			wg.Go(func() { results[i], _ = c.Check(context.Background()) })
		}
		clock.Settle()
		close(gate)
		wg.Wait()
		if dials.Load() != 1 || !slices.Equal(feed.reqs, []string{update.ManifestFile, update.ManifestSigFile}) {
			t.Fatalf("dials = %d, requests = %q; want one check", dials.Load(), feed.reqs)
		}
		for _, s := range results {
			if s.Result != update.ResultAvailable {
				t.Fatalf("a joined caller saw %+v", s)
			}
		}
	})
}

// A clock step: the schedule's next check comes exactly d after the last, and
// expectWait returns once it has ended.
func expectWait(t *testing.T, clk *clock.Manual, c *update.Checker, d time.Duration) {
	t.Helper()
	if !clk.BlockUntil(1, 5*time.Second) {
		t.Fatal("the schedule set no timer")
	}
	ended := c.Changed()
	clk.Advance(d - time.Second)
	if clk.Waiters() != 1 {
		t.Fatalf("a check came before %v", d)
	}
	clk.Advance(time.Second)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatalf("no check %v after the last", d)
	}
}

// DH-T-ELECTRONUPDATER-2: the schedule keeps its jitter bounds and back-off
// cap, and the rollout percentage is honoured by an automatic check and ignored
// by a manual one.
func TestTheScheduleBacksOffToItsCapAndHonoursTheRollout(t *testing.T) {
	update.SetJitter(t, 37*time.Minute)
	rollout := 10
	f := updatefeed.New(t, feedKeys(t), updatefeed.Options{Rollout: &rollout})
	src := source(t, f)
	clk := clock.NewManual(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	var checks atomic.Int32
	const failures = 9
	c := &update.Checker{Verifier: verifier, Running: "1.0.0", Draw: 50, Now: clk.Now,
		Dial: func(_ context.Context, manual bool) (update.Source, func(), error) {
			defer checks.Add(1)
			if manual {
				t.Error("an automatic check dialled as manual")
			}
			if checks.Load() < failures {
				return update.Source{}, nil, herr.New(update.ReasonFetch, "offline")
			}
			return src, func() {}, nil
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx, clk) }()
	t.Cleanup(func() { cancel(); <-done })

	expectWait(t, clk, c, update.StartDelay)
	for _, d := range []time.Duration{15, 30, 60, 120, 240, 480, 960, 1440} {
		expectWait(t, clk, c, d*time.Minute)
		if s := c.Status(); s.Result != update.ResultFailed || s.Notice() {
			t.Fatalf("after a failed check: %+v", s)
		}
	}
	expectWait(t, clk, c, update.Interval)
	if s := c.Status(); s.Result != update.ResultCurrent || s.Notice() || s.Detail == "" {
		t.Fatalf("an automatic check outside the rollout: %+v", s)
	}
	expectWait(t, clk, c, update.Interval+37*time.Minute)

	cancel()
	<-done
	c.Dial = func(context.Context, bool) (update.Source, func(), error) { return src, func() {}, nil }
	if s, err := c.Check(context.Background()); err != nil || s.Result != update.ResultAvailable {
		t.Fatalf("a manual check ignores the rollout: %+v, %v", s, err)
	}
	if f.Count(update.ManifestSigFile) != f.Count(update.ManifestFile) || len(f.Requests()) != 2*f.Count(update.ManifestFile) {
		t.Fatalf("requests = %q", f.Requests())
	}
}

func TestRestartPendingOnceTheProgramFileChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(path, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	img, err := update.OpenImage(path)
	if err != nil {
		t.Fatal(err)
	}
	c := &update.Checker{Image: img}
	if c.Status().RestartPending {
		t.Fatal("restart pending before any change")
	}
	later := time.Now().Add(time.Hour)
	os.Chtimes(path, later, later)
	if c.Status().RestartPending {
		t.Fatal("a touched but identical file is a change")
	}
	if err := os.WriteFile(path, []byte("new program"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !c.Status().RestartPending {
		t.Fatal("a replaced file is not restart pending")
	}
	os.WriteFile(path, []byte("old program"), 0o755)
	if !c.Status().RestartPending {
		t.Fatal("restart pending cleared without a restart")
	}
}

// DH-T-ELECTRONUPDATER-9 / item 8: different bytes of the same length with the
// modification time put back is still a replaced program.
func TestRestartPendingSeesAnEqualSizeReplacementWithItsTimestampKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(path, []byte("program one"), 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	img, err := update.OpenImage(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("program two"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("setup: size/mtime differ (%d %v, %d %v)", before.Size(), before.ModTime(), after.Size(), after.ModTime())
	}
	if !(&update.Checker{Image: img}).Status().RestartPending {
		t.Fatal("an equal-size replacement with its timestamp kept is not restart pending")
	}
}

// Every page and every stream draw reads the status, so the program file (over
// 100 MB in a release) is read again only when its change time moved, is too
// fresh to rely on or is not kept by the file system: a settled file that was
// only touched is read once, then not again. In each case a replacement of
// equal size with its timestamp put back is seen, by its change time alone.
func TestStatusReadsTheProgramFileOnlyWhenItMayHaveChanged(t *testing.T) {
	written := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		ctime, asked time.Time
		reads        int // of three looks at the unchanged file
		touched      int // of three looks once its times moved and its bytes did not
	}{
		{"settled change time", written, written.Add(update.ImageSettle), 0, 1},
		{"fresh change time", written, written.Add(update.ImageSettle - time.Nanosecond), 3, 3},
		{"no change time", time.Time{}, written.Add(time.Hour), 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dsh")
			mtime := written
			write := func(s string) {
				t.Helper()
				if err := errors.Join(os.WriteFile(path, []byte(s), 0o755), os.Chtimes(path, mtime, mtime)); err != nil {
					t.Fatal(err)
				}
			}
			stat := func() os.FileInfo {
				t.Helper()
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				return info
			}
			write("program one")
			ctime, asked := tc.ctime, tc.asked
			img, reads, err := update.OpenImageAt(path, func() time.Time { return ctime }, func() time.Time { return asked })
			if err != nil {
				t.Fatal(err)
			}
			c := &update.Checker{Image: img}
			look := func(times int, pending bool) int {
				t.Helper()
				before := *reads
				for range times {
					if got := c.Status().RestartPending; got != pending {
						t.Fatalf("RestartPending = %v, want %v", got, pending)
					}
				}
				return *reads - before
			}
			if got := look(3, false); got != tc.reads {
				t.Fatalf("the unchanged file was read %d times in 3 looks, want %d", got, tc.reads)
			}
			mtime = written.Add(time.Hour)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			asked = asked.Add(time.Hour)
			if !ctime.IsZero() {
				ctime = ctime.Add(time.Hour)
			}
			if got := look(3, false); got != tc.touched {
				t.Fatalf("the touched file was read %d times in 3 looks, want %d", got, tc.touched)
			}
			before := stat()
			write("program two")
			if after := stat(); !os.SameFile(after, before) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
				t.Fatalf("setup: identity, size or mtime differ (%d %v, %d %v)", before.Size(), before.ModTime(), after.Size(), after.ModTime())
			}
			if !ctime.IsZero() {
				ctime = ctime.Add(time.Nanosecond)
			}
			if got := look(3, true); got != 1 {
				t.Fatalf("the replaced file was read %d times, want once", got)
			}
		})
	}
}

// stallFeed serves files from memory, or, while stalled, holds each request
// until its context ends and then reports the release.
type stallFeed struct {
	memFeed
	stalled  atomic.Bool
	released chan struct{}
}

func (s *stallFeed) RoundTrip(req *http.Request) (*http.Response, error) {
	if s.stalled.Load() {
		<-req.Context().Done()
		s.released <- struct{}{}
		return nil, req.Context().Err()
	}
	return s.memFeed.RoundTrip(req)
}

func stallChecker(t *testing.T) (*update.Checker, *stallFeed) {
	t.Helper()
	files, err := updatefeed.Build(feedKeys(t), updatefeed.Options{Channel: "stable", Version: "2.0.0",
		Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: []byte("x")}})
	if err != nil {
		t.Fatal(err)
	}
	feed := &stallFeed{memFeed: memFeed{files: files}, released: make(chan struct{}, 4)}
	src := update.Source{Base: "https://updates.invalid/stable", Client: &http.Client{Transport: feed}}
	return &update.Checker{Verifier: verifier, Running: "1.0.0",
		Dial: func(context.Context, bool) (update.Source, func(), error) { return src, func() {}, nil }}, feed
}

// Item 7: a stalled feed does not outlive the caller that asked: cancelling
// releases the request, and the next check starts afresh instead of joining it.
func TestCancellingTheOnlyCallerEndsAStalledCheck(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		c, feed := stallChecker(t)
		feed.stalled.Store(true)
		ctx, cancel := context.WithCancel(context.Background())
		var cancelled error
		var wg sync.WaitGroup
		wg.Go(func() { _, cancelled = c.Check(ctx) })
		clock.Settle()
		cancel()
		wg.Wait()
		if cancelled != context.Canceled {
			t.Fatalf("cancelled check: %v", cancelled)
		}
		<-feed.released
		feed.stalled.Store(false)
		s, err := c.Check(context.Background())
		if err != nil || s.Result != update.ResultAvailable {
			t.Fatalf("check after a stalled one: %+v, %v", s, err)
		}
	})
}

// Item 7: a stalled feed with a caller that never gives up still ends, at
// CheckTimeout, as a failed fetch.
func TestAStalledCheckEndsAtItsTimeout(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		c, feed := stallChecker(t)
		feed.stalled.Store(true)
		start := time.Now()
		s, err := c.Check(context.Background())
		wantReason(t, err, update.ReasonFetch)
		if s.Result != update.ResultFailed || time.Since(start) != update.CheckTimeout {
			t.Fatalf("status = %+v after %v", s, time.Since(start))
		}
		<-feed.released
	})
}

// Item 9: every caller gets the status and error of the same check, even when
// checks follow each other closely and alternate between refused and available.
func TestEachCallerGetsTheStatusOfItsOwnCheck(t *testing.T) {
	good := source(t, updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: "2.0.0"}))
	bad := source(t, updatefeed.New(t, feedKeys(t), updatefeed.Options{Variant: updatefeed.Tampered}))
	var n atomic.Int32
	c := &update.Checker{Verifier: verifier, Running: "1.0.0",
		Dial: func(context.Context, bool) (update.Source, func(), error) {
			if n.Add(1)%2 == 0 {
				return bad, func() {}, nil
			}
			return good, func() {}, nil
		}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 10 {
				s, err := c.Check(context.Background())
				if (err == nil) != (s.Result == update.ResultAvailable) ||
					(err != nil && (s.Result != update.ResultRefused || s.Reason != string(update.ReasonSignature))) {
					t.Errorf("mismatched pair: %+v, %v", s, err)
					return
				}
			}
		})
	}
	wg.Wait()
	if n.Load() < 2 {
		t.Fatalf("only %d checks ran", n.Load())
	}
}

// A manual caller that joins an automatic check in flight shares its fetch but
// not its rollout: the automatic caller is held back, the manual one sees the
// release, and the status then shows what the manual caller was told.
func TestAManualCallerJoiningAnAutomaticCheckIgnoresTheRollout(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		rollout := 10
		files, err := updatefeed.Build(feedKeys(t), updatefeed.Options{Channel: "stable", Version: "2.0.0", Rollout: &rollout,
			Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: []byte("x")}})
		if err != nil {
			t.Fatal(err)
		}
		src := update.Source{Base: "https://updates.invalid/stable", Client: &http.Client{Transport: &memFeed{files: files}}}
		var dials atomic.Int32
		gate := make(chan struct{})
		c := &update.Checker{Verifier: verifier, Running: "1.0.0", Draw: 50,
			Dial: func(context.Context, bool) (update.Source, func(), error) {
				dials.Add(1)
				<-gate
				return src, func() {}, nil
			}}
		var wg sync.WaitGroup
		var auto, manual update.Status
		wg.Go(func() { auto, _ = c.CheckAutomatic(context.Background()) })
		clock.Settle()
		wg.Go(func() { manual, _ = c.Check(context.Background()) })
		clock.Settle()
		close(gate)
		wg.Wait()
		if dials.Load() != 1 {
			t.Fatalf("dials = %d; want the manual caller to join", dials.Load())
		}
		if auto.Result != update.ResultCurrent || auto.Notice() || auto.Detail == "" {
			t.Fatalf("automatic caller: %+v", auto)
		}
		if manual.Result != update.ResultAvailable || manual.Available != "2.0.0" {
			t.Fatalf("manual caller held to the rollout: %+v", manual)
		}
		if s := c.Status(); s.Result != update.ResultAvailable {
			t.Fatalf("status after the manual caller: %+v", s)
		}
	})
}

// A manual caller that joined an automatic check, and resumes only after a
// later check wrote a refusal, leaves the refusal in place: the newer result
// stays authoritative even when both checks carry the same CheckedAt.
func TestALaterRefusalOutlivesAnOlderManualJoiner(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		rollout := 10
		build := func(v updatefeed.Variant) map[string][]byte {
			files, err := updatefeed.Build(feedKeys(t), updatefeed.Options{Channel: "stable", Version: "2.0.0", Rollout: &rollout, Variant: v,
				Archives: map[string][]byte{runtime.GOOS + "/" + runtime.GOARCH: []byte("x")}})
			if err != nil {
				t.Fatal(err)
			}
			return files
		}
		feeds := []map[string][]byte{build(updatefeed.Valid), build(updatefeed.Tampered)}
		var dials atomic.Int32
		gate := make(chan struct{})
		c := &update.Checker{Verifier: verifier, Running: "1.0.0", Draw: 50,
			Dial: func(context.Context, bool) (update.Source, func(), error) {
				n := dials.Add(1)
				if n == 1 {
					<-gate
				}
				return update.Source{Base: "https://updates.invalid/stable",
					Client: &http.Client{Transport: &memFeed{files: feeds[min(n, 2)-1]}}}, func() {}, nil
			}}
		var newer update.Status
		c.OnJoined(func() { newer, _ = c.CheckAutomatic(context.Background()) })
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = c.CheckAutomatic(context.Background()) })
		clock.Settle()
		var manual update.Status
		wg.Go(func() { manual, _ = c.Check(context.Background()) })
		clock.Settle()
		close(gate)
		wg.Wait()
		if dials.Load() != 2 || newer.Result == update.ResultAvailable || newer.Result == "" {
			t.Fatalf("dials = %d, newer check %+v; want a second check refusing the tampered manifest", dials.Load(), newer)
		}
		if manual.Result != update.ResultAvailable {
			t.Fatalf("manual caller: %+v", manual)
		}
		if s := c.Status(); s.Result != newer.Result || s.Available != "" {
			t.Fatalf("status = %+v; the older manual joiner overwrote the newer %q", s, newer.Result)
		}
	})
}
